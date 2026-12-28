package gatewayusage

import (
	"database/sql"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-contracts"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/datadir"
	"github.com/huanminabc/juhe-ai/backend-go-platform/prommetrics"
	"github.com/huanminabc/juhe-ai/backend-go-platform/version"
)

// Prometheus HTTP / gateway metrics family, migrated from the line-by-line
// port of Node 归档 shared/prometheus-metrics.ts
// (archive moved out of the repo; retrievable from git history) onto the
// shared platform prommetrics surface (github.com/prometheus/client_golang
// behind the platform wrapper). Metric names and label sets stay frozen —
// including the fixed service="juhe-ai" label the former renderer merged
// into every series; exposition rendering and the standard go_*/process_*
// families now come from client_golang, and the Node-compat juhe_ai_process_*,
// juhe_ai_redis_stream_queue_enabled and juhe_ai_http_failure_scope_metrics_enabled
// families are gone.
//
// Labels stay bounded (route group / method / status class / outcome /
// failure scope); no paths, identifiers or error text are ever attached.
//
// D-190 (BUG-0175 wave 4 W4-E): the classifier (classifier.go) and the
// UpstreamFailureMetricRecorder port (ports.go:185-189) are wired here into
// the registry the /__aisys__/metrics endpoint serves.

const prometheusServiceName = "juhe-ai"

// prometheusServiceLabels pins the fixed service label every gateway metric
// family carries (the former renderPrometheusLabels merge).
var prometheusServiceLabels = map[string]string{"service": prometheusServiceName}

// Duration buckets mirror durationBuckets (seconds). client_golang appends
// the +Inf bucket itself.
var prometheusDurationBuckets = []float64{0.05, 0.1, 0.25, 0.5, 1, 2, 5, 10}

// First-output buckets mirror firstOutputDurationBuckets (seconds).
var prometheusFirstOutputBuckets = []float64{0.25, 0.5, 1, 2, 5, 10, 30, 60}

// Audit persistence spans lease renewal + row write + hot-search append with
// a 10s per-record deadline; the tail buckets expose slow-store degradation.
var prometheusAuditPersistBuckets = []float64{0.01, 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10}

// HTTPMetricRouteGroup mirrors HttpMetricRouteGroup.
type HTTPMetricRouteGroup = string

// Route group values.
const (
	HTTPMetricRouteHealth        HTTPMetricRouteGroup = "health"
	HTTPMetricRouteManagement    HTTPMetricRouteGroup = "management"
	HTTPMetricRoutePublicAPI     HTTPMetricRouteGroup = "public_api"
	HTTPMetricRouteGateway       HTTPMetricRouteGroup = "gateway"
	HTTPMetricRouteOther         HTTPMetricRouteGroup = "other"
	HTTPMetricRouteObservability HTTPMetricRouteGroup = "observability"
)

// HTTPMetricOutcome mirrors HttpMetricOutcome.
type HTTPMetricOutcome = string

// Outcome values.
const (
	HTTPMetricOutcomeCompleted HTTPMetricOutcome = "completed"
	HTTPMetricOutcomeAborted   HTTPMetricOutcome = "aborted"
)

// HTTPMetricFailureScope mirrors HttpMetricFailureScope.
type HTTPMetricFailureScope = string

// Failure scope values.
const (
	HTTPMetricFailureScopeNone     HTTPMetricFailureScope = "none"
	HTTPMetricFailureScopeGateway  HTTPMetricFailureScope = "gateway"
	HTTPMetricFailureScopeUpstream HTTPMetricFailureScope = "upstream"
)

// HTTPMetricRequest mirrors HttpMetricRequest.
type HTTPMetricRequest struct {
	RouteGroup  HTTPMetricRouteGroup
	Method      string
	StartedAtMs int64
	Finished    bool
}

// GatewayRedisPoolStats is the bounded connection-pool snapshot exposed by
// the gateway Redis client. go-redis exposes pool counters and current
// connection counts, but not a per-command checkout duration. PoolTimeouts
// therefore records waits that exceeded PoolTimeout, while the Redis stage
// histogram records the full acquire call including any checkout wait.
type GatewayRedisPoolStats struct {
	Hits       uint32
	Misses     uint32
	Timeouts   uint32
	TotalConns uint32
	IdleConns  uint32
	StaleConns uint32
}

// GatewayRedisServerStats contains bounded server-side Redis observations.
// EvalUsec/EvalCalls come from INFO commandstats. EventLoopLatencyMs is the
// largest latest LATENCY event when Redis latency monitoring is enabled, and
// PingRTTMs is a lightweight round-trip sample for deployments where that
// monitor is disabled.
type GatewayRedisServerStats struct {
	EvalCalls          uint64
	EvalUsec           uint64
	InstantaneousOps   uint64
	EventLoopLatencyMs int64
	PingRTTMs          int64
}

// ClassifyHTTPMetricRoute mirrors classifyHttpMetricRoute.
func ClassifyHTTPMetricRoute(path string) HTTPMetricRouteGroup {
	if path == "/__aisys__/metrics" {
		return HTTPMetricRouteObservability
	}
	if path == "/health" || path == "/__aisys__/health" || path == "/__aisys__/api/health" {
		return HTTPMetricRouteHealth
	}
	if path == "/__aipublic__" || strings.HasPrefix(path, "/__aipublic__/") {
		return HTTPMetricRoutePublicAPI
	}
	if path == "/__aisys__" || strings.HasPrefix(path, "/__aisys__/") {
		return HTTPMetricRouteManagement
	}
	if path == "/" || path == "/v1" || strings.HasPrefix(path, "/v1/") {
		return HTTPMetricRouteGateway
	}
	return HTTPMetricRouteOther
}

// prometheusMetrics owns one registry and its registered families. The
// process singleton is prometheusDefault; tests build isolated instances
// (client_golang counters cannot be reset, so per-test construction replaces
// the former global reset seam).
type prometheusMetrics struct {
	registry         *prommetrics.Registry
	requestsTotal    prommetrics.CounterVec
	requestDuration  prommetrics.HistogramVec
	inFlight         prommetrics.GaugeVec
	upstreamFailures prommetrics.CounterVec
	firstOutput      prommetrics.HistogramVec
	// 统计读面端点级延迟：endpoint 由 statreads 收敛为有界标签（约 20 个），
	// 用于发布后直接看各统计页 p95，不依赖日志聚合。
	statReadDuration prommetrics.HistogramVec
	// 请求级提前耗尽与负面缓存设计 §8 三计数器：L1 提前耗尽、L2 负面缓存
	// 命中、L2 容量拒绝。无标签维度（事件量按进程累计）。
	requestFastExhausted         prommetrics.CounterVec
	negativeCacheHits            prommetrics.CounterVec
	negativeCacheCapacityRejects prommetrics.CounterVec
	// AI 账户每分钟请求上限设计 §5.5：账户 RPM 拒绝计数（无标签维度，命中
	// 一次拒绝加 1；空向量不渲染）。
	accountRPMLimited prommetrics.CounterVec
	// 并发槽短等轮询（C308-8，2026-12-06）：等待时长直方图与按出口分类的
	// 计数。outcome 仅有界四值（acquired/concurrency_exhausted/rpm_limited/
	// aborted）；owner 路径已有独立 affinity wait 指标，不在此重复计数。
	accountConcurrencyWaits  prommetrics.CounterVec
	accountConcurrencyWaitMs prommetrics.HistogramVec
	stageDurationMs          prommetrics.HistogramVec
	// 请求级 64 次真实 attempt 截断（T315）：stage 仅有界六值，另以 other
	// 收敛未知入口，避免标签基数失控。
	requestAttemptLimitExhausted prommetrics.CounterVec
	// 容量等待出口（T315）：reason 仅有界五值（wall_budget/reset_beyond_wall/
	// budget_exhausted/single_round/handoff）。
	capacityWaitExits prommetrics.CounterVec
	// T312 Key 模型前台许可终态观测：settlement outcome 有界三值，failure stage
	// 有界七值（含兜底 other）；两族启动即预创建全部有界零值序列，告警不依赖
	// 首条记录。标签不携带 capabilityHash、账户 ID 或错误正文。
	keyModelPermitSettlements prommetrics.CounterVec
	keyModelPermitFailures    prommetrics.CounterVec
	// 账户亲和同层单向粘性与会话名额设计 §8：重绑/跨账户切换/租约/owner
	// 等待指标。reason 限定为 capacity/runtime/success/soft_threshold/slot_fallback 等有界值。
	sessionAffinityRebind         prommetrics.CounterVec
	sessionAffinityRebindFailed   prommetrics.CounterVec
	sessionAffinityBackSwitch     prommetrics.CounterVec
	sessionAffinityCrossSwitch    prommetrics.CounterVec
	sessionAffinityAccountHit     prommetrics.CounterVec
	sessionAffinityAccountMiss    prommetrics.CounterVec
	sessionAffinityLeaseHit       prommetrics.CounterVec
	sessionAffinityLeaseExpired   prommetrics.CounterVec
	sessionAffinityAffinityWaitMs prommetrics.HistogramVec
	sessionAffinitySlotWaitMs     prommetrics.HistogramVec
	sessionAffinitySlotFallback   prommetrics.CounterVec
	sessionAffinitySlotEvictions  prommetrics.CounterVec
	sessionAffinitySlotFailures   prommetrics.CounterVec
	// 策略路由设计 §3：Redis 驱动动态路由计数器运行性失败降级为无状态选择的
	// 次数。mode 仅有界两值（round-robin / weighted），不携带错误文本。
	routeCounterFallback prommetrics.CounterVec

	auditDropOnce     sync.Once
	auditDropSlot     atomic.Pointer[func() int64]
	operationDropOnce sync.Once
	operationDropSlot atomic.Pointer[func() int64]
	dbPoolOnce        sync.Once
	dbPoolSlot        atomic.Pointer[func() sql.DBStats]
	redisPoolOnce     sync.Once
	redisPoolSlot     atomic.Pointer[func() GatewayRedisPoolStats]
	redisServerOnce   sync.Once
	redisServerSlot   atomic.Pointer[func() GatewayRedisServerStats]
	auditQueueOnce    sync.Once
	auditQueueSlot    atomic.Pointer[struct {
		depth func() int
		bytes func() int64
	}]
	auditPersistOnce    sync.Once
	auditPersistTracker atomic.Pointer[prommetrics.HistogramVec]

	// T351 审计/操作日志写租约（F3/F4 keeper）与持久化失败指标面：四个计数
	// 族启动即注册，流级子序列由观察者构造（cmd 装配）预创建——F4 关闭态
	// 不构造，operation 流整体缺席。两个抓取时 gauge（lease_valid /
	// renew_age_seconds）经 NewGaugeVecFunc 读 probe 访问器，未注入的流不出
	// 序列；计数打点经 keeper/reviver/producer 观察者进入本包。
	logWriterLeaseRenewFailures prommetrics.CounterVec
	logWriterLeaseLost          prommetrics.CounterVec
	logWriterLeaseRevives       prommetrics.CounterVec
	logWriterPersistFailures    prommetrics.CounterVec
	logWriterLeaseProbeSlot     atomic.Pointer[map[string]logWriterLeaseProbeAccessors]
}

// logWriterLeaseProbeAccessors 是一条流（stream="audit"|"operation"）的写
// 租约抓取访问器：valid 读 keeper 持有态，renewedAt 读上次成功取得/续租
// 时刻（抓取时调用，age = time.Since(renewedAt)）。
type logWriterLeaseProbeAccessors struct {
	valid     func() bool
	renewedAt func() time.Time
}

func newPrometheusMetrics() *prometheusMetrics {
	registry := prommetrics.NewRegistry()
	metrics := &prometheusMetrics{
		registry:         registry,
		requestsTotal:    prommetrics.NewCounterVec(registry, "juhe_ai_http_requests_total", "Completed HTTP requests grouped without paths, identifiers, or error text.", prometheusServiceLabels, []string{"route_group", "method", "status_class", "outcome", "failure_scope", "version"}),
		requestDuration:  prommetrics.NewHistogramVec(registry, "juhe_ai_http_request_duration_seconds", "HTTP request duration grouped without paths, identifiers, or error text.", prometheusServiceLabels, []string{"route_group", "method", "status_class", "outcome", "failure_scope", "version"}, prometheusDurationBuckets),
		inFlight:         prommetrics.NewGaugeVec(registry, "juhe_ai_http_requests_in_flight", "In-flight HTTP requests grouped without paths or identifiers.", prometheusServiceLabels, []string{"route_group", "method", "version"}),
		upstreamFailures: prommetrics.NewCounterVec(registry, "juhe_ai_gateway_upstream_failures_total", "Gateway upstream attempt failures grouped by bounded failure, reason, and status classes.", prometheusServiceLabels, []string{"failure_class", "reason_class", "status_class"}),
		firstOutput:      prommetrics.NewHistogramVec(registry, "juhe_ai_gateway_first_output_duration_seconds", "Time to first upstream output for gateway requests, excluding full stream duration.", prometheusServiceLabels, []string{"method"}, prometheusFirstOutputBuckets),
		statReadDuration: prommetrics.NewHistogramVec(registry, "juhe_ai_stats_read_duration_seconds", "Statistics read endpoint duration grouped by bounded endpoint label.", prometheusServiceLabels, []string{"endpoint"}, []float64{0.01, 0.025, 0.05, 0.1, 0.2, 0.5, 1, 2, 5}),

		requestFastExhausted:          prommetrics.NewCounterVec(registry, "juhe_ai_gateway_request_fast_exhausted_total", "Request-level fast exhaustion events: one request bucket reached >=3 distinct accounts and >=5 complete non-2xx candidate rejections.", prometheusServiceLabels, nil),
		negativeCacheHits:             prommetrics.NewCounterVec(registry, "juhe_ai_gateway_request_negative_cache_hits_total", "Request negative-cache hits that served the existing dispatch-exhausted exit without further candidate scanning.", prometheusServiceLabels, nil),
		negativeCacheCapacityRejects:  prommetrics.NewCounterVec(registry, "juhe_ai_gateway_request_negative_cache_capacity_rejected_total", "Request negative-cache writes rejected because the bounded in-process store was at capacity.", prometheusServiceLabels, nil),
		accountRPMLimited:             prommetrics.NewCounterVec(registry, "juhe_ai_gateway_account_rpm_limited_total", "Account per-minute request (RPM) limit rejections at dispatch acquire time.", prometheusServiceLabels, nil),
		accountConcurrencyWaits:       prommetrics.NewCounterVec(registry, "juhe_ai_gateway_account_concurrency_waits_total", "Account concurrency short-wait retry outcomes (acquired, concurrency_exhausted, rpm_limited, aborted).", prometheusServiceLabels, []string{"outcome"}),
		accountConcurrencyWaitMs:      prommetrics.NewHistogramVec(registry, "juhe_ai_gateway_account_concurrency_wait_ms", "Time spent in the bounded account concurrency short-wait retry loop, in milliseconds.", prometheusServiceLabels, nil, []float64{120, 240, 480, 600, 900, 1200}),
		stageDurationMs:               prommetrics.NewHistogramVec(registry, "juhe_ai_gateway_stage_duration_ms", "Gateway server-side duration for bounded dispatch and persistence stages, in milliseconds.", prometheusServiceLabels, []string{"stage"}, []float64{1, 5, 10, 25, 50, 100, 250, 500, 1000, 2000, 5000, 10000, 30000}),
		requestAttemptLimitExhausted:  prommetrics.NewCounterVec(registry, "juhe_ai_gateway_request_attempt_limit_exhausted_total", "Requests stopped by the request-level real-outbound attempt limit, grouped by bounded stage.", prometheusServiceLabels, []string{"stage"}),
		capacityWaitExits:             prommetrics.NewCounterVec(registry, "juhe_ai_gateway_capacity_wait_exits_total", "Capacity-wait exits grouped by bounded reason.", prometheusServiceLabels, []string{"reason"}),
		keyModelPermitSettlements:     prommetrics.NewCounterVec(registry, "juhe_ai_gateway_key_model_permit_settlements_total", "Key-model foreground permit terminal settlements grouped by bounded outcome (complete_success, upstream_not_complete, unknown).", prometheusServiceLabels, []string{"outcome"}),
		keyModelPermitFailures:        prommetrics.NewCounterVec(registry, "juhe_ai_gateway_key_model_permit_failures_total", "Key-model foreground permit renewal or settlement failures grouped by bounded stage.", prometheusServiceLabels, []string{"stage"}),
		sessionAffinityRebind:         prommetrics.NewCounterVec(registry, "juhe_ai_gateway_session_affinity_rebind_total", "Successful account-affinity owner rebinds grouped by bounded reason.", prometheusServiceLabels, []string{"reason"}),
		sessionAffinityRebindFailed:   prommetrics.NewCounterVec(registry, "juhe_ai_gateway_session_affinity_rebind_failed_total", "Account-affinity rebind CAS misses or write failures grouped by bounded reason.", prometheusServiceLabels, []string{"reason"}),
		sessionAffinityBackSwitch:     prommetrics.NewCounterVec(registry, "juhe_ai_gateway_session_affinity_back_switch_prevented_total", "Ordering passes where an active session binding kept its owner ahead of same-layer peers that were originally ahead.", prometheusServiceLabels, nil),
		sessionAffinityCrossSwitch:    prommetrics.NewCounterVec(registry, "juhe_ai_gateway_session_affinity_cross_account_switch_total", "Successful responses landing on a different account than the session owner.", prometheusServiceLabels, nil),
		sessionAffinityAccountHit:     prommetrics.NewCounterVec(registry, "juhe_ai_gateway_session_affinity_account_hit_total", "Successful established-session requests landing on the session owner (same-account adjacent request).", prometheusServiceLabels, nil),
		sessionAffinityAccountMiss:    prommetrics.NewCounterVec(registry, "juhe_ai_gateway_session_affinity_account_miss_total", "Successful established-session requests landing on a different account than the session owner (adjacent-request miss; hit-rate denominator pair).", prometheusServiceLabels, nil),
		sessionAffinityLeaseHit:       prommetrics.NewCounterVec(registry, "juhe_ai_gateway_session_affinity_lease_hit_total", "Session-affinity claims that found an active owner lease.", prometheusServiceLabels, nil),
		sessionAffinityLeaseExpired:   prommetrics.NewCounterVec(registry, "juhe_ai_gateway_session_affinity_lease_expired_total", "Session-affinity claims that rewrote an expired owner lease.", prometheusServiceLabels, nil),
		sessionAffinityAffinityWaitMs: prommetrics.NewHistogramVec(registry, "juhe_ai_gateway_session_affinity_affinity_wait_ms", "Time spent waiting for the session-affinity owner to free a concurrency slot, in milliseconds.", prometheusServiceLabels, nil, []float64{25, 50, 100, 200, 300, 500, 1000, 2000}),
		sessionAffinitySlotWaitMs:     prommetrics.NewHistogramVec(registry, "juhe_ai_gateway_session_affinity_slot_wait_ms", "Time spent waiting for the session-affinity owner account to free a session slot, in milliseconds.", prometheusServiceLabels, nil, []float64{100, 200, 400, 600, 1000, 1500, 2000}),
		sessionAffinitySlotFallback:   prommetrics.NewCounterVec(registry, "juhe_ai_gateway_session_affinity_slot_fallback_total", "Session-slot assignments that moved away from the owner/claimed account because its slot table was full.", prometheusServiceLabels, nil),
		sessionAffinitySlotEvictions:  prommetrics.NewCounterVec(registry, "juhe_ai_gateway_session_affinity_slot_evictions_total", "Session-slot LRU evictions performed when the candidate pool had no free slot.", prometheusServiceLabels, nil),
		sessionAffinitySlotFailures:   prommetrics.NewCounterVec(registry, "juhe_ai_gateway_session_affinity_slot_failed_total", "Session-slot probe/read/touch/release/write failures (advisory; request continues).", prometheusServiceLabels, nil),
		routeCounterFallback:          prommetrics.NewCounterVec(registry, "juhe_ai_gateway_route_counter_fallback_total", "Redis dynamic route counter runtime failures degraded to stateless selection grouped by mode.", prometheusServiceLabels, []string{"mode"}),

		// T351 写租约与持久化失败面：计数族启动即注册（不依赖首条记录），
		// 流级子序列按观察者注入出现；两个抓取时 gauge 的 fn 每次抓取重读
		// probe 访问器（未注入的流返回空 map，不导出序列）。
		logWriterLeaseRenewFailures: prommetrics.NewCounterVec(registry, "juhe_ai_log_writer_lease_renew_failures_total", "Audit/operation-log writer lease renewal transport failures that stayed inside the grace window (the lease may still be valid).", prometheusServiceLabels, []string{"stream"}),
		logWriterLeaseLost:          prommetrics.NewCounterVec(registry, "juhe_ai_log_writer_lease_lost_total", "Audit/operation-log writer lease keeper ownership surrenders (grace window exceeded or 0-row rejection).", prometheusServiceLabels, []string{"stream"}),
		logWriterLeaseRevives:       prommetrics.NewCounterVec(registry, "juhe_ai_log_writer_lease_revives_total", "Writer lease keeper Revive attempts by the resident reviver, grouped by bounded result.", prometheusServiceLabels, []string{"stream", "result"}),
		logWriterPersistFailures:    prommetrics.NewCounterVec(registry, "juhe_ai_log_writer_persist_failures_total", "Audit/operation-log record persistence failures per record: renewal drop, store write error and panic isolation.", prometheusServiceLabels, []string{"stream", "result"}),
	}
	// T312：Key 模型前台许可两族在所有有界标签值上预创建零值序列，
	// 告警与查看看板不依赖首个许可事件。
	for _, outcome := range []string{"complete_success", "upstream_not_complete", "unknown"} {
		metrics.keyModelPermitSettlements.WithLabelValues(outcome)
	}
	for _, stage := range []string{
		"renew_failed", "renew_lost", "precommit_release_failed", "release_failed",
		"main_probe_fence_write_failed", "failure_intent_write_failed", "other",
	} {
		metrics.keyModelPermitFailures.WithLabelValues(stage)
	}
	// F3 audit 流恒装配（producer 恒存在）：持久化失败子序列在此预创建，
	// 告警不依赖懒注册的持久化耗时直方图。operation 流由 F4 装配时预创建。
	metrics.logWriterPersistFailures.WithLabelValues("audit", "error")
	metrics.logWriterPersistFailures.WithLabelValues("audit", "panic")
	// 两个抓取时计算的 gauge 族（T351）：样本标签值顺序与 labelNames 一致。
	prommetrics.NewGaugeVecFunc(registry, "juhe_ai_log_writer_lease_valid",
		"Whether this process currently holds a valid audit/operation-log writer lease (1 = held, 0 = lost); a stream without a wired keeper exports no series.",
		prometheusServiceLabels, []string{"stream"}, func() []prommetrics.GaugeVecSample {
			probes := metrics.logWriterLeaseProbeSlot.Load()
			if probes == nil {
				return nil
			}
			samples := make([]prommetrics.GaugeVecSample, 0, len(*probes))
			for stream, probe := range *probes {
				value := 0.0
				if probe.valid != nil && probe.valid() {
					value = 1
				}
				samples = append(samples, prommetrics.GaugeVecSample{LabelValues: []string{stream}, Value: value})
			}
			return samples
		})
	prommetrics.NewGaugeVecFunc(registry, "juhe_ai_log_writer_lease_renew_age_seconds",
		"Seconds since the last successful audit/operation-log writer lease acquire or renewal, computed at scrape time; a stream without a wired keeper exports no series.",
		prometheusServiceLabels, []string{"stream"}, func() []prommetrics.GaugeVecSample {
			probes := metrics.logWriterLeaseProbeSlot.Load()
			if probes == nil {
				return nil
			}
			samples := make([]prommetrics.GaugeVecSample, 0, len(*probes))
			for stream, probe := range *probes {
				samples = append(samples, prommetrics.GaugeVecSample{LabelValues: []string{stream}, Value: time.Since(probe.renewedAt()).Seconds()})
			}
			return samples
		})
	// build_info 是发布观测面：version/commit/schema_revision/instance_id 作为
	// 标签，值恒 1；多副本按 instance_id 区分，滚动发布时可按 version 聚合。
	prommetrics.NewGaugeVec(registry, "juhe_ai_build_info",
		"Build identity of this gateway process: version, commit, schema revision and instance.",
		prometheusServiceLabels, []string{"version", "commit", "schema_revision", "instance_id"},
	).WithLabelValues(
		version.Version,
		version.Commit,
		strconv.FormatInt(contracts.SchemaRevision, 10),
		gatewayMetricInstanceID(),
	).Set(1)
	// The upstream-failure capability gauges keep the D-190 contract
	// declaration series (client_golang gauges stay resident at their set
	// value). service stays a dynamic label here (one child per service).
	prommetrics.NewGaugeVec(registry, "juhe_ai_gateway_upstream_failure_metrics_enabled", "Whether this process exposes the gateway upstream failure metric contract.", nil, []string{"service"}).WithLabelValues(prometheusServiceName).Set(1)
	prommetrics.NewGaugeVec(registry, "juhe_ai_gateway_upstream_failure_reason_metrics_enabled", "Whether this process exposes bounded gateway upstream failure reason classes.", nil, []string{"service"}).WithLabelValues(prometheusServiceName).Set(1)
	return metrics
}

var prometheusDefault = newPrometheusMetrics()

// gatewayMetricInstanceID 是 build_info 的 instance_id 标签：显式
// JUHE_AI_INSTANCE_ID 优先，否则复用 gateway 的 stable hostname 默认。
func gatewayMetricInstanceID() string {
	if value := strings.TrimSpace(os.Getenv("JUHE_AI_INSTANCE_ID")); value != "" {
		return value
	}
	return datadir.DefaultInstanceID()
}

// MetricsHandler returns the exposition handler for the process registry
// (promhttp rendering). The composition root mounts it on the health
// listener's /__aisys__/metrics route.
func MetricsHandler() http.Handler {
	return prometheusDefault.registry.Handler()
}

// RecordStatReadDuration 记录一次统计读面端点耗时。endpoint 必须由
// statreads.statReadEndpointLabel 收敛到白名单，禁止直接传原始路径或 ID。
func RecordStatReadDuration(endpoint string, seconds float64) {
	prometheusDefault.recordStatReadDuration(endpoint, seconds)
}

func (m *prometheusMetrics) recordStatReadDuration(endpoint string, seconds float64) {
	m.statReadDuration.WithLabelValues(endpoint).Observe(seconds)
}

// HTTPMetrics is the process-wide registry handle. It implements
// UpstreamFailureMetricRecorder so the composition root can wire
// Service.WithMetrics(HTTPMetrics{}).
type HTTPMetrics struct{}

// RecordUpstreamFailure implements UpstreamFailureMetricRecorder.
func (HTTPMetrics) RecordUpstreamFailure(failureClass string, statusCode *int, reasonClass string) {
	RecordGatewayUpstreamFailureMetric(failureClass, statusCode, reasonClass)
}

// recordUpstreamFailureOn drives an isolated metrics instance (tests bind a
// dedicated registry instead of resetting the process singleton).
func (HTTPMetrics) recordUpstreamFailureOn(metrics *prometheusMetrics, failureClass string, statusCode *int, reasonClass string) {
	metrics.recordUpstreamFailure(failureClass, statusCode, reasonClass)
}

// startRequest mirrors startHttpMetricRequest: observability routes are not
// measured and a nil request is the accepted no-op shape.
func (m *prometheusMetrics) startRequest(path string, method string, startedAtMs int64) *HTTPMetricRequest {
	routeGroup := ClassifyHTTPMetricRoute(path)
	if routeGroup == HTTPMetricRouteObservability {
		return nil
	}
	normalized := normalizeHTTPMetricMethod(method)
	m.inFlight.WithLabelValues(routeGroup, normalized, version.Version).Inc()
	return &HTTPMetricRequest{RouteGroup: routeGroup, Method: normalized, StartedAtMs: startedAtMs}
}

// finishRequest mirrors finishHttpMetricRequest. A nil or already finished
// request is a no-op, so the deferred call stays single-shot.
func (m *prometheusMetrics) finishRequest(request *HTTPMetricRequest, statusCode *int, outcome HTTPMetricOutcome, finishedAtMs int64, failureScope HTTPMetricFailureScope) {
	if request == nil || request.Finished {
		return
	}
	request.Finished = true
	statusClass := classifyHTTPMetricStatus(statusCode)
	failureScopeValue := classifyHTTPMetricFailureScope(statusCode, outcome, failureScope)
	durationSeconds := float64(maxInt64(0, finishedAtMs-request.StartedAtMs)) / 1_000
	m.inFlight.WithLabelValues(request.RouteGroup, request.Method, version.Version).Dec()
	labels := []string{request.RouteGroup, request.Method, statusClass, outcome, failureScopeValue, version.Version}
	m.requestsTotal.WithLabelValues(labels...).Inc()
	m.requestDuration.WithLabelValues(labels...).Observe(durationSeconds)
}

// recordUpstreamFailure mirrors recordGatewayUpstreamFailureMetric.
func (m *prometheusMetrics) recordUpstreamFailure(failureClass string, statusCode *int, reasonClass string) {
	m.upstreamFailures.WithLabelValues(failureClass, reasonClass, classifyHTTPMetricStatus(statusCode)).Inc()
}

// recordRequestFastExhausted 计一次 L1 请求内提前耗尽触发。
func (m *prometheusMetrics) recordRequestFastExhausted() {
	m.requestFastExhausted.WithLabelValues().Inc()
}

// recordNegativeCacheHit 计一次 L2 负面缓存命中。
func (m *prometheusMetrics) recordNegativeCacheHit() {
	m.negativeCacheHits.WithLabelValues().Inc()
}

// recordNegativeCacheCapacityRejected 计一次 L2 容量上限拒绝写入。
func (m *prometheusMetrics) recordNegativeCacheCapacityRejected() {
	m.negativeCacheCapacityRejects.WithLabelValues().Inc()
}

// recordAccountRPMLimited 计一次账户 RPM 拒绝（AI 账户每分钟请求上限设计
// §5.5：命中一次占位拒绝加 1）。
func (m *prometheusMetrics) recordAccountRPMLimited() {
	m.accountRPMLimited.WithLabelValues().Inc()
}

// recordRouteCounterFallback 计一次 Redis 动态路由计数器运行性失败降级
// （策略路由设计 §3）。每次降级加 1，不按绑定数累计；mode 由调用方传有界
// 常量（round-robin / weighted）。
func (m *prometheusMetrics) recordRouteCounterFallback(mode string) {
	m.routeCounterFallback.WithLabelValues(mode).Inc()
}

func sessionAffinityMetricReason(reason string) string {
	switch reason {
	case "capacity", "runtime", "success", "soft_threshold", "slot_fallback":
		return reason
	default:
		return "other"
	}
}

func (m *prometheusMetrics) recordSessionAffinityRebind(reason string, applied bool) {
	reason = sessionAffinityMetricReason(reason)
	if applied {
		m.sessionAffinityRebind.WithLabelValues(reason).Inc()
		return
	}
	m.sessionAffinityRebindFailed.WithLabelValues(reason).Inc()
}

func (m *prometheusMetrics) recordSessionAffinityCrossAccountSwitch() {
	m.sessionAffinityCrossSwitch.WithLabelValues().Inc()
}

func (m *prometheusMetrics) recordSessionAffinityAccountHit() {
	m.sessionAffinityAccountHit.WithLabelValues().Inc()
}

func (m *prometheusMetrics) recordSessionAffinityAccountMiss() {
	m.sessionAffinityAccountMiss.WithLabelValues().Inc()
}

func (m *prometheusMetrics) recordSessionAffinityBackSwitchPrevented() {
	m.sessionAffinityBackSwitch.WithLabelValues().Inc()
}

func (m *prometheusMetrics) recordSessionAffinityLease(hit bool) {
	if hit {
		m.sessionAffinityLeaseHit.WithLabelValues().Inc()
		return
	}
	m.sessionAffinityLeaseExpired.WithLabelValues().Inc()
}

func (m *prometheusMetrics) recordSessionAffinityAffinityWait(durationMs int64) {
	if durationMs <= 0 {
		return
	}
	m.sessionAffinityAffinityWaitMs.WithLabelValues().Observe(float64(durationMs))
}

func (m *prometheusMetrics) recordAccountConcurrencyWait(durationMs int64, outcome string) {
	if durationMs <= 0 {
		return
	}
	m.accountConcurrencyWaitMs.WithLabelValues().Observe(float64(durationMs))
	m.accountConcurrencyWaits.WithLabelValues(outcome).Inc()
}

func (m *prometheusMetrics) recordSessionAffinitySlotWait(durationMs int64) {
	if durationMs <= 0 {
		return
	}
	m.sessionAffinitySlotWaitMs.WithLabelValues().Observe(float64(durationMs))
}

func (m *prometheusMetrics) recordSessionAffinitySlotFallback() {
	m.sessionAffinitySlotFallback.WithLabelValues().Inc()
}

func (m *prometheusMetrics) recordSessionAffinitySlotEviction() {
	m.sessionAffinitySlotEvictions.WithLabelValues().Inc()
}

func (m *prometheusMetrics) recordSessionAffinitySlotFailure() {
	m.sessionAffinitySlotFailures.WithLabelValues().Inc()
}

// recordFirstOutput mirrors recordGatewayFirstOutputMetric.
func (m *prometheusMetrics) recordFirstOutput(durationMs int64, method string) {
	if durationMs < 0 {
		return
	}
	m.firstOutput.WithLabelValues(normalizeHTTPMetricMethod(method)).Observe(float64(durationMs) / 1_000)
}

// gatherText renders the instance registry in the classic exposition format
// (tests make content-level assertions through it; a gather error surfaces as
// the rendered text so content assertions fail with the cause attached).
func (m *prometheusMetrics) gatherText() string {
	text, err := m.registry.GatherText()
	if err != nil {
		return "<prometheus gather error: " + err.Error() + ">"
	}
	return text
}

// StartHTTPMetricRequest mirrors startHttpMetricRequest: observability routes
// are not measured and a nil request is the accepted no-op shape.
func StartHTTPMetricRequest(path string, method string, startedAtMs int64) *HTTPMetricRequest {
	return prometheusDefault.startRequest(path, method, startedAtMs)
}

// FinishHTTPMetricRequest mirrors finishHttpMetricRequest. A nil or already
// finished request is a no-op, so the deferred call stays single-shot.
func FinishHTTPMetricRequest(request *HTTPMetricRequest, statusCode *int, outcome HTTPMetricOutcome, finishedAtMs int64, failureScope HTTPMetricFailureScope) {
	prometheusDefault.finishRequest(request, statusCode, outcome, finishedAtMs, failureScope)
}

// RecordGatewayUpstreamFailureMetric mirrors recordGatewayUpstreamFailureMetric.
func RecordGatewayUpstreamFailureMetric(failureClass string, statusCode *int, reasonClass string) {
	prometheusDefault.recordUpstreamFailure(failureClass, statusCode, reasonClass)
}

// RecordGatewayRequestFastExhaustedMetric 计一次 L1 请求内提前耗尽触发
// （请求级提前耗尽与负面缓存设计 §8）。
func RecordGatewayRequestFastExhaustedMetric() {
	prometheusDefault.recordRequestFastExhausted()
}

// RecordGatewayRequestNegativeCacheHitMetric 计一次 L2 负面缓存命中。
func RecordGatewayRequestNegativeCacheHitMetric() {
	prometheusDefault.recordNegativeCacheHit()
}

// RecordGatewayRequestNegativeCacheCapacityRejectedMetric 计一次 L2 容量上限
// 拒绝写入。
func RecordGatewayRequestNegativeCacheCapacityRejectedMetric() {
	prometheusDefault.recordNegativeCacheCapacityRejected()
}

// RecordGatewayAccountRPMLimitedMetric 计一次账户 RPM 拒绝（AI 账户每分钟
// 请求上限设计 §5.5，dispatch 占位拒绝路径调用）。
func RecordGatewayAccountRPMLimitedMetric() {
	prometheusDefault.recordAccountRPMLimited()
}

// RecordGatewayAccountConcurrencyWaitMetric 记录一次并发槽短等轮询的实际
// 等待时长与出口分类（C308-8）。durationMs<=0 时不记（首次 TryAcquire 直接
// 成功/失败不构成轮询等待）；outcome 必须由调用方收敛到有界四值
// acquired/concurrency_exhausted/rpm_limited/aborted。
func RecordGatewayAccountConcurrencyWaitMetric(durationMs int64, outcome string) {
	prometheusDefault.recordAccountConcurrencyWait(durationMs, outcome)
}

// RecordGatewayStageDurationMetric records a bounded server-side stage. Stage
// names are fixed at call sites and never contain request, account, or model IDs.
func RecordGatewayStageDurationMetric(stage string, durationMs int64) {
	prometheusDefault.stageDurationMs.WithLabelValues(stage).Observe(float64(maxInt64(durationMs, 0)))
}

// RecordGatewayRequestAttemptLimitExhaustedMetric 计一次请求级 64 次真实
// attempt 截断（T315）；stage 必须由调用方收敛到声明阶段。
func RecordGatewayRequestAttemptLimitExhaustedMetric(stage string) {
	prometheusDefault.recordRequestAttemptLimitExhausted(stage)
}

// RecordGatewayCapacityWaitExitMetric 计一次容量等待出口（T315）；reason
// 必须由调用方收敛到有界出口分类。
func RecordGatewayCapacityWaitExitMetric(reason string) {
	prometheusDefault.recordCapacityWaitExit(reason)
}

// RecordGatewayKeyModelPermitSettlementMetric 计一次 Key 模型前台许可终态结算
// （T312）；outcome 必须收敛为 complete_success / upstream_not_complete /
// unknown 三值，未知值归 unknown。
func RecordGatewayKeyModelPermitSettlementMetric(outcome string) {
	prometheusDefault.recordKeyModelPermitSettlement(outcome)
}

// RecordGatewayKeyModelPermitFailureMetric 计一次 Key 模型前台许可续租/结算
// 失败（T312）；stage 必须收敛为有界阶段值，未知值归 other。
func RecordGatewayKeyModelPermitFailureMetric(stage string) {
	prometheusDefault.recordKeyModelPermitFailure(stage)
}

func keyModelPermitSettlementOutcomeLabel(outcome string) string {
	switch outcome {
	case "complete_success", "upstream_not_complete", "unknown":
		return outcome
	default:
		return "unknown"
	}
}

func keyModelPermitFailureStageLabel(stage string) string {
	switch stage {
	case "renew_failed", "renew_lost", "precommit_release_failed", "release_failed",
		"main_probe_fence_write_failed", "failure_intent_write_failed":
		return stage
	default:
		return "other"
	}
}

func (m *prometheusMetrics) recordKeyModelPermitSettlement(outcome string) {
	m.keyModelPermitSettlements.WithLabelValues(keyModelPermitSettlementOutcomeLabel(outcome)).Inc()
}

func (m *prometheusMetrics) recordKeyModelPermitFailure(stage string) {
	m.keyModelPermitFailures.WithLabelValues(keyModelPermitFailureStageLabel(stage)).Inc()
}

func (m *prometheusMetrics) recordRequestAttemptLimitExhausted(stage string) {
	m.requestAttemptLimitExhausted.WithLabelValues(stage).Inc()
}

func (m *prometheusMetrics) recordCapacityWaitExit(reason string) {
	m.capacityWaitExits.WithLabelValues(reason).Inc()
}

// RecordGatewayRouteCounterFallbackMetric 计一次 Redis 动态路由计数器运行性
// 失败降级（策略路由设计 §3）；gatewayrouting 的降级路径每次降级调用一次。
func RecordGatewayRouteCounterFallbackMetric(mode string) {
	prometheusDefault.recordRouteCounterFallback(mode)
}

// RecordGatewaySessionAffinityRebindMetric 计一次账户亲和同层 latch 重绑结算：
// applied=false 表示 CAS 未命中/写失败（并发改绑、绑定已删或 Redis 失败）。
func RecordGatewaySessionAffinityRebindMetric(reason string, applied bool) {
	prometheusDefault.recordSessionAffinityRebind(reason, applied)
}

// RecordGatewaySessionAffinityCrossAccountSwitchMetric 计一次最终成功账户与
// 会话 owner 不同的跨账户切换（无论是否同层重绑）。
func RecordGatewaySessionAffinityCrossAccountSwitchMetric() {
	prometheusDefault.recordSessionAffinityCrossAccountSwitch()
}

// RecordGatewaySessionAffinityAccountHitMetric 计一次既有会话的相邻请求命中
// （最终成功账户与会话 owner 相同）。命中率 = hit / (hit + miss)，两项只对
// claim 前已有绑定的既有会话采样；新会话首次请求不入分母。
func RecordGatewaySessionAffinityAccountHitMetric() {
	prometheusDefault.recordSessionAffinityAccountHit()
}

// RecordGatewaySessionAffinityAccountMissMetric 计一次既有会话的相邻请求未命中
// （最终成功账户与会话 owner 不同）。
func RecordGatewaySessionAffinityAccountMissMetric() {
	prometheusDefault.recordSessionAffinityAccountMiss()
}

// RecordGatewaySessionAffinityBackSwitchPreventedMetric 计一次“亲和排序把
// owner 保留在同层 peer 之前”的排序轮次；每次 Order 最多加 1，不按比较次数
// 累计。
func RecordGatewaySessionAffinityBackSwitchPreventedMetric() {
	prometheusDefault.recordSessionAffinityBackSwitchPrevented()
}

// RecordGatewaySessionAffinityLeaseMetric 计一次 lease 判定：hit=true 表示
// claim 命中有效 owner lease；false 表示 lease 已过期并被新分配重写。
func RecordGatewaySessionAffinityLeaseMetric(hit bool) {
	prometheusDefault.recordSessionAffinityLease(hit)
}

// RecordGatewaySessionAffinityAffinityWaitMetric 记录 owner 专用并发等待
// 时长（毫秒）；非 owner 路径不调用。
func RecordGatewaySessionAffinityAffinityWaitMetric(durationMs int64) {
	prometheusDefault.recordSessionAffinityAffinityWait(durationMs)
}

// RecordGatewaySessionAffinitySlotWaitMetric 记录原账户名额等待时长。
func RecordGatewaySessionAffinitySlotWaitMetric(durationMs int64) {
	prometheusDefault.recordSessionAffinitySlotWait(durationMs)
}

// RecordGatewaySessionAffinitySlotFallbackMetric 计一次名额回退到其他账户。
func RecordGatewaySessionAffinitySlotFallbackMetric() {
	prometheusDefault.recordSessionAffinitySlotFallback()
}

// RecordGatewaySessionAffinitySlotEvictionMetric 计一次名额 LRU 驱逐。
func RecordGatewaySessionAffinitySlotEvictionMetric() {
	prometheusDefault.recordSessionAffinitySlotEviction()
}

// RecordGatewaySessionAffinitySlotFailureMetric 计一次名额探测/写入失败。
func RecordGatewaySessionAffinitySlotFailureMetric() {
	prometheusDefault.recordSessionAffinitySlotFailure()
}

// RecordGatewayFirstOutputMetric mirrors recordGatewayFirstOutputMetric.
func RecordGatewayFirstOutputMetric(durationMs int64, method string) {
	prometheusDefault.recordFirstOutput(durationMs, method)
}

// SetAuditCapturedDroppedTotal wires the F3 audit producer drop counter into
// the exposition as a scrape-time CounterFunc. Call once during composition,
// before the HTTP server starts; the first call registers the family (an
// unset accessor keeps the family absent exactly like the former render-side
// branch).
func SetAuditCapturedDroppedTotal(fn func() int64) {
	prometheusDefault.setAuditCapturedDroppedTotal(fn)
}

// setAuditCapturedDroppedTotal is the per-instance seam (tests bind isolated
// instances; the package-level entry drives the process singleton).
func (m *prometheusMetrics) setAuditCapturedDroppedTotal(fn func() int64) {
	m.setDroppedTotalFunc(&m.auditDropOnce, &m.auditDropSlot,
		"juhe_ai_audit_log_captured_dropped_total",
		"Audit captures dropped because the bounded F3 producer queue was full.", fn)
}

// SetOperationLogDroppedTotal wires the F4 operation-log producer drop counter
// into the exposition as a scrape-time CounterFunc. Call once during
// composition, before the HTTP server starts (mirror of the F3 audit seam).
func SetOperationLogDroppedTotal(fn func() int64) {
	prometheusDefault.setOperationLogDroppedTotal(fn)
}

// SetAuditLogQueueGauges wires the F3 audit producer queue depth and
// estimated byte residency gauges into the exposition. Call once during
// composition, before the HTTP server starts (W14 队列可观测面).
func SetAuditLogQueueGauges(depth func() int, bytes func() int64) {
	prometheusDefault.setAuditLogQueueGauges(depth, bytes)
}

// setAuditLogQueueGauges registers the two scrape-time gauge families once
// and swaps the accessors on later calls (mirrors setDroppedTotalFunc).
func (m *prometheusMetrics) setAuditLogQueueGauges(depth func() int, bytes func() int64) {
	accessors := &struct {
		depth func() int
		bytes func() int64
	}{depth: depth, bytes: bytes}
	m.auditQueueSlot.Store(accessors)
	m.auditQueueOnce.Do(func() {
		prommetrics.NewGaugeFunc(m.registry, "juhe_ai_audit_log_queue_depth", "Audit captures currently queued in the bounded F3 producer.", prometheusServiceLabels, func() float64 {
			if accessor := m.auditQueueSlot.Load(); accessor != nil && accessor.depth != nil {
				return float64(accessor.depth())
			}
			return 0
		})
		prommetrics.NewGaugeFunc(m.registry, "juhe_ai_audit_log_queue_bytes", "Estimated byte residency of audit captures currently queued in the bounded F3 producer.", prometheusServiceLabels, func() float64 {
			if accessor := m.auditQueueSlot.Load(); accessor != nil && accessor.bytes != nil {
				return float64(accessor.bytes())
			}
			return 0
		})
	})
}

// RecordAuditLogPersistDuration records one F3 audit persistence latency
// (result "ok" | "error" | "panic"). Push-based: the producer calls the
// composition-wired observer per record.
func RecordAuditLogPersistDuration(result string, durationSeconds float64) {
	prometheusDefault.recordAuditLogPersistDuration(result, durationSeconds)
}

func (m *prometheusMetrics) recordAuditLogPersistDuration(result string, durationSeconds float64) {
	m.auditPersistOnce.Do(func() {
		tracker := prommetrics.NewHistogramVec(m.registry, "juhe_ai_audit_log_persist_duration_seconds", "F3 audit per-record persistence latency (lease renewal + row write + hot-search append).", prometheusServiceLabels, []string{"result"}, prometheusAuditPersistBuckets)
		m.auditPersistTracker.Store(&tracker)
	})
	// T351：持久化失败计数与耗时直方图同一失败点（result=error|panic）；
	// 直方图本身保留，但告警只消费本计数（懒注册序列不再进告警表达式）。
	if result == "error" || result == "panic" {
		m.logWriterPersistFailures.WithLabelValues("audit", result).Inc()
	}
	if tracker := m.auditPersistTracker.Load(); tracker != nil {
		(*tracker).WithLabelValues(result).Observe(durationSeconds)
	}
}

// LogWriterLeaseMetrics 是写租约 keeper 指标观察者（T351）：cmd 装配层按流
// 绑定后注入 auditlog/operationlog 的 LeaseKeeper（满足两包各自的
// LeaseMetricsObserver 接口）；构造即预创建该流的续租失败/失租零值序列，
// 不依赖首个事件。
type LogWriterLeaseMetrics struct {
	metrics *prometheusMetrics
	stream  string
}

// NewLogWriterLeaseMetrics 返回绑定进程指标单例与 stream 的写租约观察者
// （stream 取 audit/operation，见 Prometheus指标暴露设计 基数约束）。
func NewLogWriterLeaseMetrics(stream string) LogWriterLeaseMetrics {
	return newLogWriterLeaseMetricsOn(prometheusDefault, stream)
}

// newLogWriterLeaseMetricsOn 是测试隔离 seam（同包测试绑定独立实例）。
func newLogWriterLeaseMetricsOn(metrics *prometheusMetrics, stream string) LogWriterLeaseMetrics {
	metrics.logWriterLeaseRenewFailures.WithLabelValues(stream)
	metrics.logWriterLeaseLost.WithLabelValues(stream)
	return LogWriterLeaseMetrics{metrics: metrics, stream: stream}
}

// ObserveLeaseRenewFailure implements the keeper observer contract: one
// transport-class renewal failure that stayed inside the grace window.
func (m LogWriterLeaseMetrics) ObserveLeaseRenewFailure() {
	m.metrics.logWriterLeaseRenewFailures.WithLabelValues(m.stream).Inc()
}

// ObserveLeaseLost implements the keeper observer contract: one ownership
// surrender (grace window exceeded or 0-row rejection).
func (m LogWriterLeaseMetrics) ObserveLeaseLost() {
	m.metrics.logWriterLeaseLost.WithLabelValues(m.stream).Inc()
}

// LogWriterLeaseReviveMetrics 返回写租约复活回路的打点函数（T351）：result
// 由复活 runner 收敛为 success/error 两值；构造即预创建该流 revives 零值
// 序列。keeper 已 Close 或 ctx 取消导致的优雅退出不打点（runner 控制）。
func LogWriterLeaseReviveMetrics(stream string) func(result string) {
	return newLogWriterLeaseReviveMetricsOn(prometheusDefault, stream)
}

// newLogWriterLeaseReviveMetricsOn 是测试隔离 seam。
func newLogWriterLeaseReviveMetricsOn(metrics *prometheusMetrics, stream string) func(result string) {
	metrics.logWriterLeaseRevives.WithLabelValues(stream, "success")
	metrics.logWriterLeaseRevives.WithLabelValues(stream, "error")
	return func(result string) {
		metrics.logWriterLeaseRevives.WithLabelValues(stream, result).Inc()
	}
}

// OperationLogPersistFailureObserver 返回 F4 producer 的持久化失败打点观察
// （T351）：result 由 producer 收敛为 error/panic 两值；构造即预创建
// operation 流零值序列——F4 关闭态（keeper 为 nil）不构造，operation 流
// 整体缺席。
func OperationLogPersistFailureObserver() func(result string) {
	return newOperationLogPersistFailureObserverOn(prometheusDefault)
}

// newOperationLogPersistFailureObserverOn 是测试隔离 seam。
func newOperationLogPersistFailureObserverOn(metrics *prometheusMetrics) func(result string) {
	metrics.logWriterPersistFailures.WithLabelValues("operation", "error")
	metrics.logWriterPersistFailures.WithLabelValues("operation", "panic")
	return func(result string) {
		metrics.logWriterPersistFailures.WithLabelValues("operation", result).Inc()
	}
}

// SetLogWriterLeaseProbe 注册一条流的写租约抓取访问器（T351）：valid 读
// keeper 持有态（lease_valid），renewedAt 读上次成功取得/续租时刻
// （renew_age_seconds 抓取时计算）。启动装配期调用，先于任何 scrape；未
// 注入的流不出序列；后续注入只换访问器（族注册恒一次）。
func SetLogWriterLeaseProbe(stream string, valid func() bool, renewedAt func() time.Time) {
	prometheusDefault.setLogWriterLeaseProbe(stream, valid, renewedAt)
}

// setLogWriterLeaseProbe 是 per-instance seam（测试绑定独立实例）。
func (m *prometheusMetrics) setLogWriterLeaseProbe(stream string, valid func() bool, renewedAt func() time.Time) {
	// 写时复制：已发布的快照可能正被抓取协程遍历，注入新流一律在新表上
	// 构造后整体替换。
	accessors := map[string]logWriterLeaseProbeAccessors{}
	if existing := m.logWriterLeaseProbeSlot.Load(); existing != nil {
		for name, probe := range *existing {
			accessors[name] = probe
		}
	}
	accessors[stream] = logWriterLeaseProbeAccessors{valid: valid, renewedAt: renewedAt}
	m.logWriterLeaseProbeSlot.Store(&accessors)
}

// setOperationLogDroppedTotal is the per-instance seam (mirror of the F3
// audit instance seam).
func (m *prometheusMetrics) setOperationLogDroppedTotal(fn func() int64) {
	m.setDroppedTotalFunc(&m.operationDropOnce, &m.operationDropSlot,
		"juhe_ai_operation_log_dropped_total",
		"Operation log records dropped because the bounded F4 producer queue was full.", fn)
}

// setDroppedTotalFunc stores the accessor and lazily registers the scrape-time
// counter exactly once per family (client_golang registrations are permanent;
// later calls only swap the accessor, mirroring the former var override).
func (m *prometheusMetrics) setDroppedTotalFunc(once *sync.Once, slot *atomic.Pointer[func() int64], name, help string, fn func() int64) {
	slot.Store(&fn)
	once.Do(func() {
		prommetrics.NewCounterFunc(m.registry, name, help, prometheusServiceLabels, func() float64 {
			if accessor := slot.Load(); accessor != nil && *accessor != nil {
				return float64((*accessor)())
			}
			return 0
		})
	})
}

// SetDBPoolStats wires the main business PostgreSQL pool stats into the
// exposition as six fixed, label-free series read at scrape time (four
// instantaneous gauges plus the two monotonic WaitCount/WaitDuration
// accumulators, which must stay counters). Call once during composition,
// before the HTTP server starts; composition roots without a managed pool
// (SQLite mode) skip the call and the family stays absent. Later calls only
// swap the provider (client_golang registrations are permanent).
func SetDBPoolStats(provider func() sql.DBStats) {
	prometheusDefault.setDBPoolStats(provider)
}

// setDBPoolStats is the per-instance seam (tests bind isolated instances; the
// package-level entry drives the process singleton).
func (m *prometheusMetrics) setDBPoolStats(provider func() sql.DBStats) {
	m.dbPoolSlot.Store(&provider)
	m.dbPoolOnce.Do(func() {
		read := func() (sql.DBStats, bool) {
			if accessor := m.dbPoolSlot.Load(); accessor != nil && *accessor != nil {
				return (*accessor)(), true
			}
			return sql.DBStats{}, false
		}
		gauge := func(name, help string, value func(sql.DBStats) float64) {
			prommetrics.NewGaugeFunc(m.registry, name, help, nil, func() float64 {
				if stats, ok := read(); ok {
					return value(stats)
				}
				return 0
			})
		}
		gauge("juhe_ai_gateway_db_pool_open_connections", "Open connections in the main business PostgreSQL pool.", func(stats sql.DBStats) float64 { return float64(stats.OpenConnections) })
		gauge("juhe_ai_gateway_db_pool_in_use_connections", "Connections in use in the main business PostgreSQL pool.", func(stats sql.DBStats) float64 { return float64(stats.InUse) })
		gauge("juhe_ai_gateway_db_pool_idle_connections", "Idle connections in the main business PostgreSQL pool.", func(stats sql.DBStats) float64 { return float64(stats.Idle) })
		gauge("juhe_ai_gateway_db_pool_max_open_connections", "Max open connections allowed in the main business PostgreSQL pool.", func(stats sql.DBStats) float64 { return float64(stats.MaxOpenConnections) })
		prommetrics.NewCounterFunc(m.registry, "juhe_ai_gateway_db_pool_wait_count_total", "Cumulative count of waits for a free main business PostgreSQL pool connection.", nil, func() float64 {
			if stats, ok := read(); ok {
				return float64(stats.WaitCount)
			}
			return 0
		})
		prommetrics.NewCounterFunc(m.registry, "juhe_ai_gateway_db_pool_wait_duration_seconds_total", "Cumulative time spent waiting for a free main business PostgreSQL pool connection.", nil, func() float64 {
			if stats, ok := read(); ok {
				return stats.WaitDuration.Seconds()
			}
			return 0
		})
	})
}

// SetGatewayRedisPoolStats wires the gateway Redis connection-pool snapshot
// into the exposition. The provider is read at scrape time and contains only
// bounded pool counters, never account IDs or request data.
func SetGatewayRedisPoolStats(provider func() GatewayRedisPoolStats) {
	prometheusDefault.setGatewayRedisPoolStats(provider)
}

func (m *prometheusMetrics) setGatewayRedisPoolStats(provider func() GatewayRedisPoolStats) {
	m.redisPoolSlot.Store(&provider)
	m.redisPoolOnce.Do(func() {
		read := func() (GatewayRedisPoolStats, bool) {
			if accessor := m.redisPoolSlot.Load(); accessor != nil && *accessor != nil {
				return (*accessor)(), true
			}
			return GatewayRedisPoolStats{}, false
		}
		gauge := func(name, help string, value func(GatewayRedisPoolStats) float64) {
			prommetrics.NewGaugeFunc(m.registry, name, help, nil, func() float64 {
				if stats, ok := read(); ok {
					return value(stats)
				}
				return 0
			})
		}
		gauge("juhe_ai_gateway_redis_pool_hits_total", "Cumulative Redis connection-pool command hits.", func(stats GatewayRedisPoolStats) float64 { return float64(stats.Hits) })
		gauge("juhe_ai_gateway_redis_pool_misses_total", "Cumulative Redis connection-pool command misses that needed a new connection or waited for pool capacity.", func(stats GatewayRedisPoolStats) float64 { return float64(stats.Misses) })
		gauge("juhe_ai_gateway_redis_pool_timeouts_total", "Cumulative Redis connection-pool checkout timeouts.", func(stats GatewayRedisPoolStats) float64 { return float64(stats.Timeouts) })
		gauge("juhe_ai_gateway_redis_pool_total_connections", "Current total connections in the gateway Redis pool.", func(stats GatewayRedisPoolStats) float64 { return float64(stats.TotalConns) })
		gauge("juhe_ai_gateway_redis_pool_idle_connections", "Current idle connections in the gateway Redis pool.", func(stats GatewayRedisPoolStats) float64 { return float64(stats.IdleConns) })
		gauge("juhe_ai_gateway_redis_pool_stale_connections_total", "Cumulative stale connections removed from the gateway Redis pool.", func(stats GatewayRedisPoolStats) float64 { return float64(stats.StaleConns) })
	})
}

// SetGatewayRedisServerStats wires bounded Redis INFO/LATENCY observations
// into the exposition. The provider is called at scrape time with its own
// short timeout by the composition root.
func SetGatewayRedisServerStats(provider func() GatewayRedisServerStats) {
	prometheusDefault.setGatewayRedisServerStats(provider)
}

func (m *prometheusMetrics) setGatewayRedisServerStats(provider func() GatewayRedisServerStats) {
	m.redisServerSlot.Store(&provider)
	m.redisServerOnce.Do(func() {
		read := func() (GatewayRedisServerStats, bool) {
			if accessor := m.redisServerSlot.Load(); accessor != nil && *accessor != nil {
				return (*accessor)(), true
			}
			return GatewayRedisServerStats{}, false
		}
		gauge := func(name, help string, value func(GatewayRedisServerStats) float64) {
			prommetrics.NewGaugeFunc(m.registry, name, help, nil, func() float64 {
				if stats, ok := read(); ok {
					return value(stats)
				}
				return 0
			})
		}
		gauge("juhe_ai_gateway_redis_server_eval_calls_total", "Cumulative Redis server-side EVAL calls from INFO commandstats.", func(stats GatewayRedisServerStats) float64 { return float64(stats.EvalCalls) })
		gauge("juhe_ai_gateway_redis_server_eval_duration_seconds_total", "Cumulative Redis server-side EVAL execution time from INFO commandstats.", func(stats GatewayRedisServerStats) float64 { return float64(stats.EvalUsec) / 1_000_000 })
		gauge("juhe_ai_gateway_redis_server_instantaneous_ops_per_sec", "Redis server instantaneous operations per second from INFO stats.", func(stats GatewayRedisServerStats) float64 { return float64(stats.InstantaneousOps) })
		gauge("juhe_ai_gateway_redis_server_event_loop_latency_ms", "Largest latest Redis latency-monitor event in milliseconds; zero means no event was reported.", func(stats GatewayRedisServerStats) float64 { return float64(maxInt64(stats.EventLoopLatencyMs, 0)) })
		gauge("juhe_ai_gateway_redis_server_ping_rtt_ms", "Latest Redis PING round-trip sample in milliseconds.", func(stats GatewayRedisServerStats) float64 { return float64(maxInt64(stats.PingRTTMs, 0)) })
	})
}

func normalizeHTTPMetricMethod(method string) string {
	switch strings.ToUpper(strings.TrimSpace(method)) {
	case "GET", "POST", "PUT", "PATCH", "DELETE", "HEAD", "OPTIONS":
		return strings.ToUpper(strings.TrimSpace(method))
	}
	return "OTHER"
}

func classifyHTTPMetricStatus(statusCode *int) string {
	if statusCode == nil {
		return "unknown"
	}
	status := *statusCode
	// Node: !Number.isInteger(statusCode) || !statusCode || <100 || >599.
	if status == 0 || status < 100 || status > 599 {
		return "unknown"
	}
	return strconv.Itoa(status/100) + "xx"
}

func classifyHTTPMetricFailureScope(statusCode *int, outcome HTTPMetricOutcome, failureScope HTTPMetricFailureScope) HTTPMetricFailureScope {
	if outcome == HTTPMetricOutcomeCompleted && classifyHTTPMetricStatus(statusCode) == "5xx" {
		if failureScope == HTTPMetricFailureScopeNone || failureScope == "" {
			return HTTPMetricFailureScopeGateway
		}
		return failureScope
	}
	return HTTPMetricFailureScopeNone
}

func maxInt64(a, b int64) int64 {
	if a > b {
		return a
	}
	return b
}
