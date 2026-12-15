package main

// T363/F1：普通请求的共享上游故障桶恢复接线。完整成功交付后清理同账号
// upstream 桶（baseUrl / provider）；上游失败透传、非 2xx、诊断流量不清理。

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
)

type chainProxyHealthRecorder struct {
	upstreamFailures  []string
	upstreamSuccesses []string
}

func (r *chainProxyHealthRecorder) OrderAsync(_ context.Context, accounts []gatewaydispatch.AccountCandidate, _ *gatewaydispatch.ModelPriority) (gatewaydispatch.ProxyHealthOrder, error) {
	return gatewaydispatch.ProxyHealthOrder{Accounts: accounts}, nil
}

func (r *chainProxyHealthRecorder) RecordFailureAsync(context.Context, gatewaydispatch.AccountCandidate, string) error {
	return nil
}

func (r *chainProxyHealthRecorder) RecordUpstreamFailureAsync(_ context.Context, account gatewaydispatch.AccountCandidate, message string) error {
	r.upstreamFailures = append(r.upstreamFailures, account.ID+":"+message)
	return nil
}

func (r *chainProxyHealthRecorder) RecordUpstreamSuccessAsync(_ context.Context, account gatewaydispatch.AccountCandidate) error {
	r.upstreamSuccesses = append(r.upstreamSuccesses, account.ID)
	return nil
}

func proxyHealthDispatchResult(status int) gatewaydispatch.UpstreamDispatchResult {
	return gatewaydispatch.UpstreamDispatchResult{
		Account:  gatewaydispatch.AccountCandidate{ID: "acc_1"},
		Response: gatewaydispatch.NewGatewayUpstreamResponseForTransform(status, http.Header{}, io.NopCloser(bytes.NewReader(nil))),
	}
}

func TestW1RecordProxyHealthUpstreamSuccessBounds(t *testing.T) {
	loop, _ := w1LoopWithEngine(t, &w1FakeLocks{})
	recorder := &chainProxyHealthRecorder{}
	loop.c.engine.ProxyHealth = recorder
	current := &gatewaypreauth.DispatchContext{}
	current.UsageContext.TrafficSource = "gateway"
	handling := gatewayresponse.UpstreamResponseHandlingResult{ProtocolValidatedSuccess: true}

	loop.recordProxyHealthUpstreamSuccess(context.Background(), current, proxyHealthDispatchResult(http.StatusOK), handling)
	if len(recorder.upstreamSuccesses) != 1 || recorder.upstreamSuccesses[0] != "acc_1" {
		t.Fatalf("完整成功必须清理上游桶: %v", recorder.upstreamSuccesses)
	}

	// 诊断流量不清理。
	current.UsageContext.TrafficSource = "manual_account_test"
	loop.recordProxyHealthUpstreamSuccess(context.Background(), current, proxyHealthDispatchResult(http.StatusOK), handling)
	if len(recorder.upstreamSuccesses) != 1 {
		t.Fatalf("诊断流量不得清理上游桶: %v", recorder.upstreamSuccesses)
	}

	// 上游失败透传不清理。
	current.UsageContext.TrafficSource = "gateway"
	handling.PassthroughUpstreamFailure = true
	loop.recordProxyHealthUpstreamSuccess(context.Background(), current, proxyHealthDispatchResult(http.StatusOK), handling)
	if len(recorder.upstreamSuccesses) != 1 {
		t.Fatalf("上游失败透传不得清理上游桶: %v", recorder.upstreamSuccesses)
	}

	// 非 2xx（完整响应）不清理。
	handling.PassthroughUpstreamFailure = false
	loop.recordProxyHealthUpstreamSuccess(context.Background(), current, proxyHealthDispatchResult(http.StatusBadGateway), handling)
	if len(recorder.upstreamSuccesses) != 1 {
		t.Fatalf("非 2xx 响应不得清理上游桶: %v", recorder.upstreamSuccesses)
	}

	// 端口缺席：no-op。
	loop.c.engine.ProxyHealth = nil
	loop.recordProxyHealthUpstreamSuccess(context.Background(), current, proxyHealthDispatchResult(http.StatusOK), handling)
}
