package main

// Node 迁移接线对照族的回归测试（BUG-0266 排查发现的同型断线，对齐 Node
// routes.ts 的三处链面接线）：
//
//   - clientStrategyViewOf 投影：InterpretSemantics 三画像门
//     （client-profiles/strategy.ts 的 gatewayClientAllowsUpstreamSemantic
//     Interpretation）+ CodexCompactionExpected / RetryPreCommitProtocolError /
//     AllowClientSourceAccountAvoidance 从 G18 Opaque 上下文投影；
//   - codex 压缩 SSE 的派发等待期保活（routes.ts:1229-1239：10s 间隔
//     compaction 保活块，startCompactSseWaitHeartbeat）；
//   - 半开探测租约的成功确认（routes.ts:2484 confirmHalfOpenSuccess）。
//
// 释放兜底（routes.ts:2520 releaseHalfOpenLease）在 run 循环响应轮 defer 内
// 内联，engine 为具体类型不可 mock、run 级测试需整套账户/上游 fixture——
// 当前无断言级覆盖，由成功臂 confirm 测试 + 引擎回调幂等语义
//（suppression.go 的 leaseID 匹配释放，二次调用 no-op）共同保证行为面。

import (
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaycodex"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaygemini"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// TestV1WaitForRecoverableFailures：等待偏好回正（Node routes.ts:1281-1283）
// ——多分组未切完默认 false（引擎立即上抛、链面先切备用分组）；单分组与
// 切组跳数达上限时 true（无可切、只能等）；强制等待置位覆盖一切。
func TestV1WaitForRecoverableFailures(t *testing.T) {
	multiGroupContext := func(bindings int) *gatewaypreauth.DispatchContext {
		rows := make([]gatewayruntimecache.GatewayAPIKeyGroupBindingRow, bindings)
		return &gatewaypreauth.DispatchContext{
			APIKeyRecord: &gatewayruntimecache.GatewayAPIKeyRow{GroupBindings: rows},
		}
	}

	t.Run("multi_group_unswitched_defaults_to_switch_first", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		if loop.waitForRecoverableFailures(multiGroupContext(2)) {
			t.Fatal("多分组未切完必须默认先切组（引擎不等待）")
		}
	})

	t.Run("single_group_waits", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		if !loop.waitForRecoverableFailures(multiGroupContext(1)) {
			t.Fatal("单分组无可切必须等待")
		}
	})

	t.Run("no_api_key_record_waits", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		if !loop.waitForRecoverableFailures(&gatewaypreauth.DispatchContext{}) {
			t.Fatal("无 API Key 记录（bindings=0）必须等待（Node ?? 0 同义）")
		}
	})

	t.Run("fallback_switches_reaching_limit_waits", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		loop.fallbackSwitches = 1
		if !loop.waitForRecoverableFailures(multiGroupContext(2)) {
			t.Fatal("切组跳数已达分组上限（bindings-1）后无可切必须等待")
		}
	})

	t.Run("force_flag_overrides", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		loop.forceRecoverableFailureWait = true
		if !loop.waitForRecoverableFailures(multiGroupContext(5)) {
			t.Fatal("强制等待置位必须覆盖切组优先")
		}
	})

	// T302 复审 P1-1：正常路由把 APIKeyRecord 收窄为选中分组单绑定，完整
	// 绑定序只在 GroupFallbackAPIKeyRecord；只看收窄记录会把多分组误判为单
	// 分组而永久等待。
	t.Run("narrowed_record_reads_un_narrowed_fallback_record", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		if loop.waitForRecoverableFailures(narrowedMultiGroupContext(1, 2)) {
			t.Fatal("收窄记录 + 未收窄回退记录的多分组请求必须先切组（引擎不等待）")
		}
		loop.fallbackSwitches = 1
		if !loop.waitForRecoverableFailures(narrowedMultiGroupContext(1, 2)) {
			t.Fatal("未收窄回退记录的切组跳数达上限后必须等待")
		}
	})
}

// narrowedMultiGroupContext 模拟正常路由的生产形态：APIKeyRecord 只剩选中
// 分组单绑定，未收窄记录保留 crossGroup 个绑定（T302 复审 P1-1）。
func narrowedMultiGroupContext(narrowedBindings, crossGroupBindings int) *gatewaypreauth.DispatchContext {
	narrowed := make([]gatewayruntimecache.GatewayAPIKeyGroupBindingRow, narrowedBindings)
	crossGroup := make([]gatewayruntimecache.GatewayAPIKeyGroupBindingRow, crossGroupBindings)
	return &gatewaypreauth.DispatchContext{
		APIKeyRecord:              &gatewayruntimecache.GatewayAPIKeyRow{GroupBindings: narrowed},
		GroupFallbackAPIKeyRecord: &gatewayruntimecache.GatewayAPIKeyRow{GroupBindings: crossGroup},
	}
}

// TestV1CapacityWaitSingleRound：容量等待的一轮切组信号必须只来自「多分组且
// 仍有未耗尽后备分组」。媒体创建域虽不等待可恢复失败，但容量等待不属于该
// 豁免（T302 复审 P0-2）。
func TestV1CapacityWaitSingleRound(t *testing.T) {
	multiGroupContext := func(bindings int) *gatewaypreauth.DispatchContext {
		rows := make([]gatewayruntimecache.GatewayAPIKeyGroupBindingRow, bindings)
		return &gatewaypreauth.DispatchContext{
			APIKeyRecord: &gatewayruntimecache.GatewayAPIKeyRow{GroupBindings: rows},
		}
	}

	t.Run("multi_group_pending_fallback_switches_first", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		if !loop.capacityWaitSingleRound(multiGroupContext(2)) {
			t.Fatal("多分组未切完必须一轮短退避后先切组")
		}
	})

	t.Run("single_group_capacity_waits", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		if loop.capacityWaitSingleRound(multiGroupContext(1)) {
			t.Fatal("单分组无可切必须继续容量等待")
		}
	})

	t.Run("fallback_exhausted_capacity_waits", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		loop.fallbackSwitches = 1
		if loop.capacityWaitSingleRound(multiGroupContext(2)) {
			t.Fatal("后备分组已切完必须继续容量等待")
		}
	})

	t.Run("stateless_media_capacity_waits", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		media := multiGroupContext(2)
		media.RequestLane = gatewayproto.LaneImage
		if loop.capacityWaitSingleRound(media) {
			t.Fatal("媒体创建域的容量等待不得被可恢复失败豁免连带为一轮切组")
		}
	})

	// T302 复审 P1-1：生产形态下只看收窄记录会漏掉未耗尽后备分组。
	t.Run("narrowed_record_pending_fallback_switches_first", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		if !loop.capacityWaitSingleRound(narrowedMultiGroupContext(1, 2)) {
			t.Fatal("收窄记录 + 未收窄回退记录必须一轮短退避后先切组")
		}
	})

	// T302 复审 P1-2：interaction 亲和锚定候选单一且链面禁止切组，置位会让
	// 容量失败在 500ms 后直接终态，必须保持引擎内等待。
	t.Run("interaction_affinity_capacity_waits", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		affinity := narrowedMultiGroupContext(1, 2)
		affinity.InteractionResourceAffinity = &gatewaygemini.AffinityBinding{}
		if loop.capacityWaitSingleRound(affinity) {
			t.Fatal("interaction 亲和锚定禁止切组，不得置位单轮切组信号")
		}
		// T302 复审 N-5：亲和锚定同样切不了组，可恢复失败必须等待；否则
		// 本地短屏蔽/预检半开时既不等待也不切组，直接 503。
		if !loop.waitForRecoverableFailures(affinity) {
			t.Fatal("interaction 亲和锚定必须等待可恢复失败")
		}
	})
}

// TestV1ClientStrategyViewProjection：投影源必须是 preflight 冻结的 G18 上下文
// （strategy.Opaque），语义解释门收窄到 codex / claude_code / gemini_cli 三画像
// （此前恒 true 的死逻辑），Opaque 缺失时压缩期望与重试信号 fail-closed。
func TestV1ClientStrategyViewProjection(t *testing.T) {
	opaqueContext := func(compactionExpected bool, signal string) gatewaycodex.OpenAIGatewayClientStrategyContext {
		return gatewaycodex.OpenAIGatewayClientStrategyContext{
			ClientProfile:                     "codex",
			CodexCompactionExpected:           compactionExpected,
			AllowClientSourceAccountAvoidance: true,
			RetryCoordination: gatewaycodex.GatewayClientRetryCoordination{
				PreCommitFailureSignal: signal,
			},
		}
	}

	t.Run("codex_compaction_full_projection", func(t *testing.T) {
		view := clientStrategyViewOf(&gatewaypreauth.DispatchContext{
			ClientStrategy: gatewaypreauth.ClientStrategyContext{
				ClientProfile:      "codex",
				DownstreamProtocol: "responses_sse",
				Opaque:             opaqueContext(true, gatewaycodex.FailureSignalProtocolErrorEvent),
			},
		})
		if !view.InterpretSemantics || !view.CodexCompactionExpected ||
			!view.RetryPreCommitProtocolError || !view.AllowClientSourceAccountAvoidance {
			t.Fatalf("G18 上下文字段必须完整投影: %+v", view)
		}
	})

	t.Run("interpretation_gate_three_profiles_only", func(t *testing.T) {
		for _, profile := range []string{"codex", "claude_code", "gemini_cli"} {
			view := clientStrategyViewOf(&gatewaypreauth.DispatchContext{
				ClientStrategy: gatewaypreauth.ClientStrategyContext{ClientProfile: profile},
			})
			if !view.InterpretSemantics {
				t.Fatalf("画像 %s 必须允许上游语义解释", profile)
			}
		}
		for _, profile := range []string{"", "openai", "unknown_client"} {
			view := clientStrategyViewOf(&gatewaypreauth.DispatchContext{
				ClientStrategy: gatewaypreauth.ClientStrategyContext{ClientProfile: profile},
			})
			if view.InterpretSemantics {
				t.Fatalf("画像 %q 不得允许上游语义解释（三画像门）", profile)
			}
		}
	})

	t.Run("non_protocol_error_signal_not_projected", func(t *testing.T) {
		view := clientStrategyViewOf(&gatewaypreauth.DispatchContext{
			ClientStrategy: gatewaypreauth.ClientStrategyContext{
				ClientProfile: "codex",
				Opaque:        opaqueContext(false, gatewaycodex.FailureSignalHTTPError),
			},
		})
		if view.RetryPreCommitProtocolError {
			t.Fatal("http_error 信号不得映射为预提交协议错误重试")
		}
	})

	t.Run("missing_opaque_fails_closed", func(t *testing.T) {
		view := clientStrategyViewOf(&gatewaypreauth.DispatchContext{
			ClientStrategy: gatewaypreauth.ClientStrategyContext{ClientProfile: "codex"},
		})
		if view.CodexCompactionExpected || view.RetryPreCommitProtocolError ||
			view.AllowClientSourceAccountAvoidance {
			t.Fatalf("Opaque 缺失时必须 fail-closed: %+v", view)
		}
		if !view.InterpretSemantics {
			t.Fatal("codex 画像的解释门按 ClientProfile 判定，不依赖 Opaque")
		}
	})
}

// signalingResponseWriter 是线程安全的心跳写观察器：Write 加互斥并计数/发
// 信号（心跳 goroutine 与测试 goroutine 的同步点），替代对非线程安全
// httptest.ResponseRecorder 的直接轮询（-race 下必挂的竞态写法）。
type signalingResponseWriter struct {
	mu      sync.Mutex
	written int
	wrote   chan struct{}
	header  http.Header
}

func newSignalingResponseWriter() *signalingResponseWriter {
	return &signalingResponseWriter{wrote: make(chan struct{}, 16), header: http.Header{}}
}

func (w *signalingResponseWriter) Header() http.Header { return w.header }

func (w *signalingResponseWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.written += len(p)
	select {
	case w.wrote <- struct{}{}:
	default:
	}
	return len(p), nil
}

func (w *signalingResponseWriter) WriteHeader(int) {}

func (w *signalingResponseWriter) totalWritten() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.written
}

// TestV1CompactSseWaitHeartbeat：压缩等待保活的预计算判定（routes.ts:2939-2948
// shouldKeepCodexCompactSseAliveDuringUpstreamWait，调度内核通用化设计 5.6 收敛
// 为 compactWaitKeepaliveOf 一次判定）与挂载生命周期（Start 立即写首个保活块，
// Stop 置空；run 收尾 defer 兜底）。子测试按 handler 装配顺序先经
// compactWaitKeepaliveOf 预计算 loop.compactWaitKeepalive，再验证挂载面只
// 消费该布尔。
func TestV1CompactSseWaitHeartbeat(t *testing.T) {
	compactionContext := func() *gatewaypreauth.DispatchContext {
		return &gatewaypreauth.DispatchContext{
			ClientStrategy: gatewaypreauth.ClientStrategyContext{
				ClientProfile:      "codex",
				DownstreamProtocol: "responses_sse",
				Opaque: gatewaycodex.OpenAIGatewayClientStrategyContext{
					ClientProfile:           "codex",
					CodexCompactionExpected: true,
				},
			},
		}
	}
	streamRequest := func(t *testing.T) *gatewaypreauth.GatewayRequest {
		t.Helper()
		return bodyAttachedRequest(t, http.MethodPost, "/v1/responses",
			`{"model":"gpt-test","stream":true,"input":[]}`)
	}
	// prepareKeepalive 镜像 handler 装配点的预计算接线（设计 5.6）：三要素在
	// 初始上下文上一次判定写入 loop.compactWaitKeepalive，挂载与预算心跳排除
	// 两处消费点只读该布尔。
	prepareKeepalive := func(t *testing.T, loop *v1DispatchLoop, context *gatewaypreauth.DispatchContext) bool {
		t.Helper()
		loop.compactWaitKeepalive = compactWaitKeepaliveOf(loop.req, context)
		return loop.compactWaitKeepalive
	}

	t.Run("compaction_sse_starts_and_writes_keepalive", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		loop.req = streamRequest(t)
		writer := newSignalingResponseWriter()
		loop.res = gatewaypreauth.NewTrackingWriter(writer)
		loop.waitCommitState = &gatewayresponse.DownstreamCommitState{}

		if !prepareKeepalive(t, loop, compactionContext()) {
			t.Fatal("codex 压缩 SSE 请求的预计算保活布尔必须置位")
		}
		loop.startCompactSseWaitHeartbeat(t.Context(), compactionContext())
		if loop.compactWaitHeartbeat == nil {
			t.Fatal("codex 压缩 SSE 等待保活必须挂载")
		}
		// Start 首个保活块异步写出：经信号 channel 等待（同步点，无竞态）。
		select {
		case <-writer.wrote:
		case <-time.After(2 * time.Second):
			t.Fatal("等待保活必须在等待期写出保活块")
		}
		loop.stopCompactSseWaitHeartbeat()
		if loop.compactWaitHeartbeat != nil {
			t.Fatal("停止后心跳实例必须置空")
		}
		if writer.totalWritten() == 0 {
			t.Fatal("停止前必须已有保活块写出")
		}
	})

	t.Run("non_compaction_request_not_mounted", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		loop.req = streamRequest(t)
		loop.waitCommitState = &gatewayresponse.DownstreamCommitState{}
		nonCompaction := compactionContext()
		nonCompaction.ClientStrategy.Opaque = gatewaycodex.OpenAIGatewayClientStrategyContext{
			ClientProfile: "codex",
		}
		if prepareKeepalive(t, loop, nonCompaction) {
			t.Fatal("codexCompactionExpected=false 预计算保活布尔必须为 false")
		}
		loop.startCompactSseWaitHeartbeat(t.Context(), nonCompaction)
		if loop.compactWaitHeartbeat != nil {
			t.Fatal("codexCompactionExpected=false 不得挂载等待保活")
		}
	})

	t.Run("non_stream_request_not_mounted", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		loop.req = bodyAttachedRequest(t, http.MethodPost, "/v1/responses",
			`{"model":"gpt-test","stream":false,"input":[]}`)
		if prepareKeepalive(t, loop, compactionContext()) {
			t.Fatal("非流式请求的预计算保活布尔必须为 false")
		}
		loop.startCompactSseWaitHeartbeat(t.Context(), compactionContext())
		if loop.compactWaitHeartbeat != nil {
			t.Fatal("非流式请求不得挂载等待保活")
		}
	})

	t.Run("non_codex_profile_not_mounted", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		loop.req = streamRequest(t)
		other := compactionContext()
		other.ClientStrategy.ClientProfile = "openai"
		if prepareKeepalive(t, loop, other) {
			t.Fatal("非 codex 画像的预计算保活布尔必须为 false")
		}
		loop.startCompactSseWaitHeartbeat(t.Context(), other)
		if loop.compactWaitHeartbeat != nil {
			t.Fatal("非 codex 画像不得挂载压缩等待保活")
		}
	})

	t.Run("non_responses_sse_protocol_not_mounted", func(t *testing.T) {
		loop := newV1TestLoop(t, &recordingFailureSink{})
		loop.req = streamRequest(t)
		jsonDownstream := compactionContext()
		jsonDownstream.ClientStrategy.DownstreamProtocol = "openai_json"
		if prepareKeepalive(t, loop, jsonDownstream) {
			t.Fatal("非 responses_sse 下游协议的预计算保活布尔必须为 false")
		}
		loop.startCompactSseWaitHeartbeat(t.Context(), jsonDownstream)
		if loop.compactWaitHeartbeat != nil {
			t.Fatal("非 responses_sse 下游协议不得挂载压缩等待保活")
		}
	})
}

// TestV1HalfOpenLeaseConfirmOnProtocolSuccess：协议验证成功时必须调用引擎带出
// 的半开成功确认（routes.ts:2484）；未验证成功不触碰。BUG-0377 P3-6 收敛后
// 半开确认与锁复位同属「租约仍在行上」的确认集（confirmLeaseBoundSuccessSideEffects），
// 响应轮在其返回后立即释放租约。
func TestV1HalfOpenLeaseConfirmOnProtocolSuccess(t *testing.T) {
	newLoop := func() *v1DispatchLoop {
		return newV1TestLoop(t, &recordingFailureSink{})
	}

	t.Run("protocol_success_confirms_half_open", func(t *testing.T) {
		loop := newLoop()
		confirmed := false
		loop.confirmLeaseBoundSuccessSideEffects(
			gatewaydispatch.UpstreamDispatchResult{ConfirmHalfOpenSuccess: func() bool { confirmed = true; return true }},
			gatewayresponse.UpstreamResponseHandlingResult{ProtocolValidatedSuccess: true})
		if !confirmed {
			t.Fatal("协议验证成功必须执行半开成功确认")
		}
	})

	t.Run("non_validated_success_skips_confirm", func(t *testing.T) {
		loop := newLoop()
		confirmed := false
		loop.confirmLeaseBoundSuccessSideEffects(
			gatewaydispatch.UpstreamDispatchResult{ConfirmHalfOpenSuccess: func() bool { confirmed = true; return true }},
			gatewayresponse.UpstreamResponseHandlingResult{ProtocolValidatedSuccess: false})
		if confirmed {
			t.Fatal("未协议验证成功不得执行半开成功确认")
		}
	})
}
