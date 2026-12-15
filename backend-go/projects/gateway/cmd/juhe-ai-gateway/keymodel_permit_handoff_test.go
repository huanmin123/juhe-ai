package main

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
)

type permitHandoffSink struct {
	recordingFailureSink
	disconnected []gatewaypreauth.FailureResponseInput
}

func (s *permitHandoffSink) RecordGatewayFailureWithoutResponse(in gatewaypreauth.FailureResponseInput) {
	s.disconnected = append(s.disconnected, in)
}

func TestKeyModelPermitLossHandoff(t *testing.T) {
	for _, mode := range []string{"fallback_503", "disconnect", "committed", "client_already_closed"} {
		t.Run(mode, func(t *testing.T) {
			sink := &permitHandoffSink{}
			loop := newV1TestLoop(t, &sink.recordingFailureSink)
			loop.c.preauth.Responses = sink
			conn := &interruptFakeConn{}
			if mode == "disconnect" || mode == "committed" {
				loop.res = gatewaypreauth.NewTrackingWriter(&interruptFakeWriter{conn: conn, sink: &strings.Builder{}})
			}
			if mode == "committed" {
				loop.waitCommitState = &gatewayresponse.DownstreamCommitState{}
				loop.waitCommitState.MarkSemanticCommitted(8)
				loop.res.WriteHeader(http.StatusOK)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if mode == "client_already_closed" {
				cancel()
			}
			if !loop.settleDispatchError(ctx, gatewaydispatch.ErrKeyModelPermitLost) || loop.fallbackSwitches != 0 {
				t.Fatal("许可失效不应继续服务端重试")
			}
			if mode == "client_already_closed" {
				if len(sink.inputs)+len(sink.disconnected) != 0 {
					t.Fatal("客户端已经断开，不应再交接")
				}
				return
			}
			if len(sink.inputs)+len(sink.disconnected) != 1 {
				t.Fatalf("交接应只记账一次，写响应 %d 次，断连 %d 次", len(sink.inputs), len(sink.disconnected))
			}
			if mode == "committed" && (!loop.res.WritableEnded() || loop.res.StatusCode() != http.StatusOK) {
				t.Fatal("已提交语义输出时只断开连接，保持已发送状态")
			}
			if (mode == "disconnect" || mode == "committed") != (len(sink.disconnected) == 1 && conn.closeCalls == 1) {
				t.Fatalf("交接类型与可用传输能力不符，断连 %d 次", conn.closeCalls)
			}
			in := append(sink.inputs, sink.disconnected...)[0]
			if in.StatusCode != http.StatusServiceUnavailable || in.ResponsePayload.Error.Code != gatewaypreauth.GatewayStreamClientRetryErrorCode ||
				in.Audit.Outcome != gatewaypreauth.AuditOutcomeGatewayFailed || in.Audit.ErrorPhase != "dispatch" || in.Audit.ErrorCode != gatewaydispatch.KeyModelPermitLostCode ||
				in.FailureAttribution != "gateway_capacity" || (in.RecordUsage != nil && !*in.RecordUsage) {
				t.Errorf("许可丢失的交接或归因错误：%+v", in)
			}
		})
	}
}
