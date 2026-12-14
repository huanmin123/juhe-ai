package gatewaydispatch

// circuitaudit_returnresponse_keymodel_test.go — BUG-0267 追加验收：
// ReturnResponse 透传分支对 key-model 准入尝试的 unknown 结算。
//
// 修复前：keyModel 结算位于 ReturnResponse 分支 return 之后的公共路径，
// 对透传路径不可达——准入前台许可（foreground permit）在 settle 前由
// renewal 持续续租，等于永久泄漏该 capability 的前台准入位。
// 修复后：与 circuit 同构就地 ReportUnknown（settle-once 幂等，Node :1876
// reportUpstreamNotComplete 同分支语义）。
//
// 断言核心是许可真实释放：分支返回后同一 capability 必须立即可重新
// AdmitForeground（ForegroundAdmitted）；若回归为不结算，准入返回 busy，
// 泄漏被本测试拦截。前台上限大于 1 时（2026-12-14 T347 续由 2 上调为 4），
// 测试先把同一 capability 的其余许可预占，使被测尝试只拿最后一位——否则
// 泄漏 1 个许可后仍能再次准入，探针失去判别力。层级选择与
// circuitaudit_returnresponse_unknown_test.go 相同（单元级直驱
// handleUpstreamAttemptResponse，引擎级 fixture 不装配 key-model 准入面）。

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch/gatewayupstream"
)

func TestReturnResponseBranchSettlesKeyModelPermit(t *testing.T) {
	h := newAttemptErrorHarness(t)
	kstore := gatewayaccounteffects.NewInMemoryKeyModelRuntimeStore(gatewayaccounteffects.SystemClock{})
	route := gatewayaccounteffects.GatewayKeyModelCapability{
		AccountID: "km-rr-acc",
		Capability: gatewayaccounteffects.CapabilityKey{
			CredentialSourceAccountID: "km-rr-source",
			ClientModel:               "gpt-test",
			ClientEndpointFamily:      "chat_completions",
			FinalUpstreamModel:        "gpt-upstream",
			UpstreamEndpointMode:      "chat_json",
			DispatchRevision:          3,
		},
	}
	for i := 1; i < gatewayaccounteffects.KeyModelForegroundLimit; i++ {
		held, err := kstore.AdmitForeground(context.Background(), route.Capability, fmt.Sprintf("km-rr-held-%d", i))
		if err != nil || held.Status != gatewayaccounteffects.ForegroundAdmitted {
			t.Fatalf("预占第 %d 个许可 = %+v err = %v, want admitted", i, held, err)
		}
	}
	preparation, err := gatewayaccounteffects.PrepareGatewayKeyModelAttempt(context.Background(), kstore,
		gatewayaccounteffects.PrepareGatewayKeyModelAttemptInput{
			Route:         route,
			RequestID:     "km-rr-req",
			AttemptID:     "km-rr-1",
			FailureBudget: gatewayaccounteffects.NewGatewayKeyModelFailureBudget(),
			Scheduler:     gatewayaccounteffects.NewManualScheduler(),
			Logger:        gatewayaccounteffects.NopLogger{},
		})
	if err != nil {
		t.Fatalf("PrepareGatewayKeyModelAttempt: %v", err)
	}
	if preparation.Status != gatewayaccounteffects.AttemptPreparationAdmitted || preparation.Attempt == nil {
		t.Fatalf("preparation = %s, want admitted+attempt", preparation.Status)
	}

	// fake dispatcher 配置为 ReturnResponse：失败响应直接透传。
	failed := gatewayupstream.NewGatewayUpstreamResponseForTransform(
		http.StatusServiceUnavailable, http.Header{},
		io.NopCloser(strings.NewReader(`{"error":{"message":"upstream unavailable"}}`)),
	)
	dispatcher := h.engine.FailureDispatcher.(*fakeFailureDispatcher)
	dispatcher.failedResult = FailedUpstreamResponseResult{
		Action:   FailedResponseActionReturnResponse,
		Response: failed,
	}

	keepSlot := false
	var result *UpstreamDispatchResult
	attemptIndex := 1
	account := testAccounts("a-1")[0]
	loop := upstreamAttemptLoopContext{
		in:                     h.input,
		account:                account,
		upstreamUrls:           []string{"https://upstream.example/v1/chat/completions"},
		usageContext:           h.input.usageContext,
		auditCapture:           h.input.auditCapture,
		signal:                 h.input.signal,
		concurrencySlot:        &ConcurrencySlot{Acquired: true},
		keepConcurrencySlotRef: &keepSlot,
		resultRef:              &result,
	}
	responseCtx := upstreamAttemptResponseContext{
		loop:                          &loop,
		account:                       account,
		response:                      failed,
		upstreamURL:                   "https://upstream.example/v1/chat/completions",
		attemptIndex:                  &attemptIndex,
		attemptStartedAt:              gatewayupstream.NowMs(),
		auditAttemptID:                "km-rr-1",
		hotQualityAttempt:             &hotQualityAttemptHandle{},
		keyModelAttempt:               preparation.Attempt,
		firstByteDeadlineTriggeredRef: atomicBoolPtr(false),
	}
	kind, stop, err := h.engine.handleUpstreamAttemptResponse(context.Background(), responseCtx)
	if err != nil {
		t.Fatalf("handleUpstreamAttemptResponse: %v", err)
	}
	if kind != responseKindSelected || stop != responseStopNone {
		t.Fatalf("kind=%v stop=%v, want (selected, none)", kind, stop)
	}
	if result == nil || result.Response == nil || result.Response.Status() != http.StatusServiceUnavailable {
		t.Fatalf("透传结果 = %+v, want 503 响应经 resultRef 返回", result)
	}

	// 断言 1：keyModel 尝试已结算（settle-once 终态信号关闭）。
	select {
	case <-preparation.Attempt.WaitTerminal():
	default:
		t.Fatal("ReturnResponse 分支必须结算 keyModel 尝试（WaitTerminal 未关闭，许可续租泄漏）")
	}

	// 断言 2：前台许可已真实释放——同一 capability 立即可再次准入；
	// 不结算时 renewal 持续持锁，其余位已预占，此处会拿到 busy。
	readmission, err := kstore.AdmitForeground(context.Background(), route.Capability, "km-rr-probe-2")
	if err != nil {
		t.Fatalf("AdmitForeground(回归探针): %v", err)
	}
	if readmission.Status != gatewayaccounteffects.ForegroundAdmitted {
		t.Fatalf("回归准入 = %s, want admitted（许可未释放，透传路径泄漏前台准入位）", readmission.Status)
	}
	// 探针占掉释放出的最后一位：再准入必须 busy，证明上面的 admitted 来自许可
	// 释放而非上限未满。
	if extra, err := kstore.AdmitForeground(context.Background(), route.Capability, "km-rr-probe-3"); err != nil || extra.Status != gatewayaccounteffects.ForegroundBusy {
		t.Fatalf("探针后再准入 = %+v err = %v, want busy", extra, err)
	}
}
