package main

// DD3-D3 保留测试：realtime token 面 429 熔断响应携带 Connection: close
// （与主链 sendPreAuthCircuitResponse 同口径）。compat 入口守卫与 scope
// 预解析随 2026-11-09 openai-compatible files / containers / vector_stores
// 本地运行时退役（chain.compat 不再装配，相关测试已删除）。

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
)

// ddD3RealtimeBlockedCircuits 是 realtime 计数面的替身：Record 返回已达阈值
// 的 Blocked 决策（带 Retry-After），验证 429 渲染头。
type ddD3RealtimeBlockedCircuits struct{}

func (ddD3RealtimeBlockedCircuits) InspectPreAuthCircuit(context.Context, gatewaypreauth.PreAuthCircuitInput) (gatewaypreauth.CircuitDecision, error) {
	return gatewaypreauth.CircuitDecision{}, nil
}

func (ddD3RealtimeBlockedCircuits) RecordPreAuthFailure(context.Context, gatewaypreauth.PreAuthFailureInput) (gatewaypreauth.CircuitDecision, error) {
	retryAfter := int64(7)
	return gatewaypreauth.CircuitDecision{
		Blocked:           true,
		Reason:            "pre_auth_failures",
		RetryAfterSeconds: &retryAfter,
	}, nil
}

func (ddD3RealtimeBlockedCircuits) InspectClientIPErrorCircuit(context.Context, gatewaypreauth.ClientIPErrorCircuitInput) (gatewaypreauth.CircuitDecision, error) {
	return gatewaypreauth.CircuitDecision{}, nil
}

func (ddD3RealtimeBlockedCircuits) RecordClientIPErrorCircuitSuccess(context.Context, gatewaypreauth.ClientIPErrorCircuitInput) error {
	return nil
}

func (ddD3RealtimeBlockedCircuits) RecordClientIPErrorCircuitSample(context.Context, gatewaypreauth.ClientIPErrorCircuitSampleInput) (gatewaypreauth.CircuitDecision, error) {
	return gatewaypreauth.CircuitDecision{}, nil
}

// TestDD3D3RealtimeTokenCircuitBlocked429CarriesConnectionClose 钉住：
// realtime token 面 429 熔断响应携带 Connection: close（与主链
// sendPreAuthCircuitResponse 同口径）。
func TestDD3D3RealtimeTokenCircuitBlocked429CarriesConnectionClose(t *testing.T) {
	inner := newSlogObservability(slog.New(slog.NewTextHandler(io.Discard, nil)), gatewaypreauth.SystemClock{})
	chain := &gatewayChain{
		preauth: &gatewaypreauth.Service{
			Responses:     &recordingFailureSink{},
			Observability: inner,
			Clock:         gatewaypreauth.SystemClock{},
			Circuits:      &ddD3RealtimeBlockedCircuits{},
			IPPolicy:      traceTestNoopIPPolicy{},
		},
		observability: inner,
		clock:         gatewaypreauth.SystemClock{},
	}
	recorder := httptest.NewRecorder()
	res := gatewaypreauth.NewTrackingWriter(recorder)
	req := gatewaypreauth.NewGatewayRequest(httptest.NewRequest(http.MethodGet, "/v1/realtime?model=mock", nil))
	blocked, failure := chain.recordRealtimeTokenPreAuthFailure(context.Background(), req, res, "bad-token", gatewaypreauth.PreAuthFailureInvalidAPIKey)
	if !blocked || failure == nil || failure.status != http.StatusTooManyRequests {
		t.Fatalf("blocked = %v, failure = %+v, want Blocked 429", blocked, failure)
	}
	if recorder.Code != http.StatusTooManyRequests {
		t.Fatalf("状态码 = %d, want 429", recorder.Code)
	}
	if got := recorder.Header().Get("Connection"); got != "close" {
		t.Fatalf("Connection 头 = %q, want close（DD3-D3）", got)
	}
	if got := recorder.Header().Get("Retry-After"); got != "7" {
		t.Fatalf("Retry-After 头 = %q, want 7", got)
	}
}
