package gatewaydispatch

import (
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
)

// 流式首响默认 200 秒与 270 秒墙钟的两次尝试形态组合单测（D-043）。
//
// 镜像常量声明在测试内：gateway 模块没有可引用的种子默认常量，真实默认由
// maintenance/internal/schema/pg_schema.go 种子与
// jobs/internal/jobssettings/defaults.go 回退默认承载，等值关系由
// jobs seed_consistency_test、gateway settings_test / compose_test 的断言钉住。
// 墙钟 270s 与最终响应保留 2s 直接取 gatewayrouting.Default* 常量（与真实
// 路径同源）；最小启动窗口 30s 无 gatewayrouting 常量，来源是 settings
// 种子/回退默认（internal/settings/store.go），由 settings_test 钉 30000。
const (
	compositionFirstResponseDefaultMs      = int64(200_000)
	compositionAttemptStartMinWindowMs     = int64(30_000)
	compositionFinalResponseReserveMs      = gatewayrouting.DefaultGatewayFinalResponseReserveMs
	compositionWallBudgetDefaultMs         = gatewayrouting.DefaultGatewayRequestWallBudgetMs
	compositionC2ClippedSecondAttemptMs    = int64(65_000)
	compositionStartGateRejectionElapsedMs = int64(238_000)
)

// TestStreamFirstResponseDefault200WallBudgetComposition 钉住默认值组合下的
// 两次尝试形态：第一次尝试耗满约 203 秒（200s 语义看门狗 + 约 3s 响应头）后，
// 启动门放行第二次尝试，其首字截止被墙钟预提交线裁到约 65 秒；已耗时
// 238 秒时启动门拒绝新尝试（可用 = 270s − 238s − 2s = 30s ≤ 30s）。
func TestStreamFirstResponseDefault200WallBudgetComposition(t *testing.T) {
	engine, _, _ := newTestEngine(t)
	coordination := newTestCoordination(t)
	sink := &fakeAuditSink{}
	capture := AuditCapture{Context: &frozenAudit{sink: sink}, Sink: sink}

	const acceptedAtMs = int64(1_800_000_000_000)
	newBudgetAtElapsed := func(elapsedMs int64) *gatewayrouting.GatewayRequestWallBudget {
		fixedNow := acceptedAtMs + elapsedMs
		budget, err := gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{
			RequestAcceptedAtMs: acceptedAtMs,
			BudgetMs:            nil, // 默认 270s（DefaultGatewayRequestWallBudgetMs）
			Now:                 func() int64 { return fixedNow },
		}, nil)
		if err != nil {
			t.Fatalf("wall budget: %v", err)
		}
		return budget
	}

	// 第一次尝试耗尽（203s）：启动门放行（65s 可用 > 30s 门槛）。
	budget := newBudgetAtElapsed(203_000)
	if err := engine.assertGatewayRequestWallBudgetAvailableForAttempt(budget, coordination.RequestAttemptTracker, capture, compositionFinalResponseReserveMs, compositionAttemptStartMinWindowMs); err != nil {
		t.Fatalf("已耗时 203s 应放行第二次尝试: %v", err)
	}
	nowMs := acceptedAtMs + 203_000
	// C2 预提交线裁剪（dispatchsingle.go 同形态：PrecommitRemainingMs + min）。
	precommitRemainingMs, err := budget.PrecommitRemainingMs(gatewayrouting.PrecommitBudgetInput{
		NowMs:                  &nowMs,
		FinalResponseReserveMs: ptrInt64(compositionFinalResponseReserveMs),
	})
	if err != nil {
		t.Fatalf("precommit remaining: %v", err)
	}
	if precommitRemainingMs != compositionC2ClippedSecondAttemptMs {
		t.Fatalf("已耗时 203s 的预提交剩余 = %d, want %d", precommitRemainingMs, compositionC2ClippedSecondAttemptMs)
	}
	clippedMs, err := budget.ClipFirstByteDeadlineMs(gatewayrouting.FirstByteDeadlineClipInput{
		NowMs:                  &nowMs,
		FirstByteDeadlineMs:    compositionFirstResponseDefaultMs,
		FinalResponseReserveMs: ptrInt64(compositionFinalResponseReserveMs),
	})
	if err != nil {
		t.Fatalf("clip first byte deadline: %v", err)
	}
	if clippedMs != compositionC2ClippedSecondAttemptMs {
		t.Fatalf("已耗时 203s 的第二次尝试首字截止应被裁到 %d, got %d", compositionC2ClippedSecondAttemptMs, clippedMs)
	}

	// 启动门拒绝点（238s）：可用 30s ≤ 30s 门槛，墙钟终态接管。
	exhausted := newBudgetAtElapsed(compositionStartGateRejectionElapsedMs)
	err = engine.assertGatewayRequestWallBudgetAvailableForAttempt(exhausted, coordination.RequestAttemptTracker, capture, compositionFinalResponseReserveMs, compositionAttemptStartMinWindowMs)
	var budgetErr *GatewayRequestWallBudgetExhaustedError
	if !errorsAs(err, &budgetErr) {
		t.Fatalf("已耗时 238s 应拒启新尝试, got %v", err)
	}
	if budgetErr.MinimumMeaningfulAttemptMs != compositionAttemptStartMinWindowMs {
		t.Fatalf("MinimumMeaningfulAttemptMs = %d, want %d", budgetErr.MinimumMeaningfulAttemptMs, compositionAttemptStartMinWindowMs)
	}
	// 238s 处预提交剩余 = 30s：第二次尝试即便放行也只能再等 30s（语义看门狗
	// 先于首响配置到期），与拒启点重合印证「200 + 约 65」形态的边界。
	exhaustedNowMs := acceptedAtMs + compositionStartGateRejectionElapsedMs
	exhaustedRemainingMs, err := exhausted.PrecommitRemainingMs(gatewayrouting.PrecommitBudgetInput{
		NowMs:                  &exhaustedNowMs,
		FinalResponseReserveMs: ptrInt64(compositionFinalResponseReserveMs),
	})
	if err != nil {
		t.Fatalf("exhausted precommit remaining: %v", err)
	}
	if exhaustedRemainingMs != compositionAttemptStartMinWindowMs {
		t.Fatalf("已耗时 238s 的预提交剩余 = %d, want %d（= 启动门槛）", exhaustedRemainingMs, compositionAttemptStartMinWindowMs)
	}

	// 全程无输出、无等待的纯墙钟上界：两次尝试合计不超过预算（270s）。
	if compositionWallBudgetDefaultMs != 270_000 {
		t.Fatalf("DefaultGatewayRequestWallBudgetMs = %d, want 270000（D-043 依赖该上界）", compositionWallBudgetDefaultMs)
	}
}
