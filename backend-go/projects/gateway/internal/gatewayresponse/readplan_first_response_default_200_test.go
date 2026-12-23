package gatewayresponse

import "testing"

// 流式首响默认 200 秒（D-043）与 30 秒流中空闲的「取先到者」契约钉值。
//
// 生产形态（2026-12 只读取证）：GPT Responses 思考期上游持续发非事件字节
// （形态与 SSE 注释保活一致），事件停在 created/in_progress——字节活跃刷新
// 原始空闲计时，语义锚点（最近一次 SSE 事件）不动；首段数据到达后，读取
// 计划取原始空闲剩余与语义剩余中较小者。完全静默时 30 秒空闲先行切断，
// 与首响取值无关。
const (
	readPlan200ProfileFirstResponseMs   = int64(200_000) // textFirstResponseTimeoutSeconds 种子默认
	readPlan200ProfileIdleMs            = int64(30_000)  // textStreamIdleTimeoutSeconds 种子默认
	readPlan200ProfileUncommittedLifeMs = int64(1_800_000)
)

func readPlan200Profile() TimeoutProfile {
	return TimeoutProfile{
		FirstResponseTimeoutMs:          readPlan200ProfileFirstResponseMs,
		IdleTimeoutMs:                   readPlan200ProfileIdleMs,
		UncommittedAttemptMaxLifetimeMs: readPlan200ProfileUncommittedLifeMs,
	}
}

// 首段数据已到达（尝试开始即收到 200 + SSE 头两事件）、语义未提交、无挂起
// 事件的公共状态。
func readPlan200ActiveStatus(lastActivityAt int64) StreamReadPlanStatus {
	return StreamReadPlanStatus{
		WaitingForFirstChunk:   false,
		LastUpstreamActivityAt: lastActivityAt,
		LastSseEventActivityAt: 0, // 语义锚点 = 最近一次 SSE 事件 = 尝试开始时刻
		UpstreamChunkReceived:  true,
		SemanticResultReceived: false,
		PendingProtocolEvent:   false,
		ParserSkipped:          false,
	}
}

// TestReadPlanFirstResponseDefault200BytesActivePinsTakeEarlierOfTwo 钉住
// 「字节活跃、无有效输出」的两点（前 170 秒由空闲计划滚动，最后 30 秒切到
// 语义计划——两点合起来才体现取先到者）：
//   - T0+150s（最近字节在当前）：空闲剩余 30s < 语义剩余 50s → upstream_activity。
//   - T0+180s（最近字节在当前）：语义剩余 20s ≤ 空闲剩余 30s → semantic_result。
func TestReadPlanFirstResponseDefault200BytesActivePinsTakeEarlierOfTwo(t *testing.T) {
	profile := readPlan200Profile()

	plan := BuildGatewayStreamReadPlan(profile, 0, readPlan200ActiveStatus(150_000), 150_000)
	if plan == nil || plan.TimeoutKind != "upstream_activity" {
		t.Fatalf("T0+150s 应选中空闲计划 upstream_activity, got %+v", plan)
	}
	if plan.TimeoutMs != 30_000 {
		t.Fatalf("T0+150s 空闲剩余 = %d, want 30000", plan.TimeoutMs)
	}

	plan = BuildGatewayStreamReadPlan(profile, 0, readPlan200ActiveStatus(180_000), 180_000)
	if plan == nil || plan.TimeoutKind != "semantic_result" {
		t.Fatalf("T0+180s 应切到语义计划 semantic_result, got %+v", plan)
	}
	if plan.TimeoutMs != 20_000 {
		t.Fatalf("T0+180s 语义剩余 = %d, want 20000", plan.TimeoutMs)
	}
}

// TestReadPlanFirstResponseDefault200SilentCutByIdle 钉住完全静默形态：
// 首段数据后无任何新字节，30 秒空闲先行切断（T0+10s 时空闲剩余 20s），
// 200s 首响不参与。
func TestReadPlanFirstResponseDefault200SilentCutByIdle(t *testing.T) {
	plan := BuildGatewayStreamReadPlan(readPlan200Profile(), 0, readPlan200ActiveStatus(0), 10_000)
	if plan == nil || plan.TimeoutKind != "upstream_activity" {
		t.Fatalf("静默期应选中空闲计划 upstream_activity, got %+v", plan)
	}
	if plan.TimeoutMs != 20_000 {
		t.Fatalf("静默期 T0+10s 空闲剩余 = %d, want 20000", plan.TimeoutMs)
	}
	if plan.SemanticResultTimeoutMs == nil || *plan.SemanticResultTimeoutMs != 190_000 {
		t.Fatalf("静默期语义剩余应随行暴露 = %v, want 190000", plan.SemanticResultTimeoutMs)
	}
}
