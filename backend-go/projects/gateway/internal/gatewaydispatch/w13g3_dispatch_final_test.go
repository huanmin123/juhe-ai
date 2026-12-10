package gatewaydispatch

// w13g3 第六轮（dispatch 收尾）：候选过滤空原因回退、失败处理器未知动作
// 落点、带期限的竞态中止、空正文管道。全部 fake 驱动。
// （固定指纹排除 / Key 池瞬态代选择用例已随账户多 key 退役删除。）
//
// 追加不可达/不可稳定触发登记：
//   - attemptoutcomes.go:87（half-open 成功结算的 complete 分支）：
//     automaticAccountStateMutationAllowed 要求 probe 流量，而 probe 流量
//     绕过本地抑制（bypass），永不持有 half-open 租约，两条件互斥。
//   - body.go:511-515 / 731-736 的 settledAt > deadline 分支：读取先于
//     precommit 定时器完成时 settledAt <= deadline 恒真；反之 precommit
//     竞态先触发，不会进入 readDone 分支，需纳秒级竞态才可能触发。

import (
	"context"
	"errors"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

func TestW13g3CandidateFilterDefaultReasonAndErrors(t *testing.T) {
	req := newTestRequest(t, `{"model":"gpt-test","stream":true}`)

	t.Run("empty capability reason falls back to default", func(t *testing.T) {
		pipeline, engine, _, _ := newPipeline(t)
		engine.Driver = &w13g3SilentMismatchDriver{fakeDriver: &fakeDriver{mismatchAll: true}}
		args := w13g3CandidateArgs(req, testAccounts("a-1"), &w13g3Coordinator{
			nextFallback: &gatewayrouting.GatewayRouteFallbackDecision{Attempted: true},
		})
		result, err := pipeline.FilterOpenAIGatewayRequestCandidateAccounts(context.Background(), args)
		if err != nil {
			t.Fatalf("filter: %v", err)
		}
		if result.Outcome != gatewaypreauth.CandidateOutcomeFallback || result.Reason != "request_capability_mismatch" {
			t.Fatalf("result = %#v", result)
		}
	})

	t.Run("unsupported model fallback error surfaces", func(t *testing.T) {
		pipeline, engine, _, _ := newPipeline(t)
		engine.Driver = &fakeDriver{}
		noMatch := []AccountCandidate{{ID: "a-1", SupportedModels: []string{"other"}}}
		args := w13g3CandidateArgs(req, noMatch, &w13g3Coordinator{fallbackErr: errW13g3})
		if _, err := pipeline.FilterOpenAIGatewayRequestCandidateAccounts(context.Background(), args); !errors.Is(err, errW13g3) {
			t.Fatalf("expected fallback error, got %v", err)
		}
		args.RouteCoordinator = &w13g3Coordinator{completeErr: errW13g3}
		if _, err := pipeline.FilterOpenAIGatewayRequestCandidateAccounts(context.Background(), args); !errors.Is(err, errW13g3) {
			t.Fatalf("expected complete failure error, got %v", err)
		}
	})
}

// w13g3SilentMismatchDriver 报告不匹配但不给原因（触发默认原因回退）。
type w13g3SilentMismatchDriver struct {
	*fakeDriver
}

func (d *w13g3SilentMismatchDriver) GatewayRequestCapabilityMismatchReason(req *gatewaypreauth.GatewayRequest, accounts []AccountCandidate) string {
	return ""
}

func TestW13g3UnknownHandlerActionEndsSkip(t *testing.T) {
	h := newAttemptErrorHarness(t)
	h.engine.FailureDispatcher = &w13g3ClearActionDispatcher{inner: h.engine.FailureDispatcher.(*fakeFailureDispatcher)}
	proven := &PrimaryStartedGatewayTransportError{Err: &StartedTransportError{Err: errors.New("连接被重置")}}
	_, kind, stop, err := h.errorContext(testAccounts("a-1")[0], proven, nil)
	if kind != errorKindHandled || err != nil || stop.kind != errorStopSkipAccount {
		t.Fatalf("expected plain skip stop, got kind=%v stop=%v err=%v", kind, stop, err)
	}
}

// w13g3ClearActionDispatcher 抹掉动作标记（未知动作分支）。
type w13g3ClearActionDispatcher struct {
	inner *fakeFailureDispatcher
}

func (d *w13g3ClearActionDispatcher) HandleFailedUpstreamResponse(ctx context.Context, input FailedUpstreamResponseInput) (FailedUpstreamResponseResult, error) {
	return d.inner.HandleFailedUpstreamResponse(ctx, input)
}

func (d *w13g3ClearActionDispatcher) HandleUpstreamRequestError(ctx context.Context, input UpstreamRequestErrorInput) (UpstreamRequestErrorResult, error) {
	result, err := d.inner.HandleUpstreamRequestError(ctx, input)
	result.Action = ""
	return result, err
}

func (d *w13g3ClearActionDispatcher) IsOpaqueUpstreamFailoverAllowed(req *gatewaypreauth.GatewayRequest) bool {
	return d.inner.IsOpaqueUpstreamFailoverAllowed(req)
}

func TestW13g3CanAttemptFallbackSingleBinding(t *testing.T) {
	single := &gatewayruntimecache.GatewayAPIKeyRow{ID: "k", GroupBindings: []gatewayruntimecache.GatewayAPIKeyGroupBindingRow{
		{GroupID: "group-1", Status: "active", GroupEnabled: 1},
	}}
	if CanAttemptApiKeyGroupFallback(single, "group-1", nil) {
		t.Fatal("single binding must not allow fallback")
	}
}
