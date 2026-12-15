package main

import (
	"context"
	"net/http"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproxyhealth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
)

func TestT388ExhaustionWarningDimension(t *testing.T) {
	tests := []struct {
		name string
		want string
		run  func(*v1DispatchLoop) bool
	}{
		{"first_byte_guard", "first_byte_timeout", func(l *v1DispatchLoop) bool {
			return l.settleFirstByteDeadlineCutoverVerdict(context.Background(), gatewaydispatch.UpstreamDispatchResult{}, gatewayresponse.UpstreamResponseHandlingResult{Message: "首字超时"})
		}},
		{"first_byte_no_target", "first_byte_timeout", func(l *v1DispatchLoop) bool {
			return l.settleSpeedFirstCutoverError(context.Background(), &gatewaydispatch.NormalRouteFirstByteCutoverError{AccountID: "slow", Message: "首字超时"}, gatewayproxyhealth.LatencyDimensionFirstByte, 0)
		}},
		{"total_time_no_target", "total_time_timeout", func(l *v1DispatchLoop) bool {
			return l.settleSpeedFirstCutoverError(context.Background(), &gatewaydispatch.NormalRouteFirstByteCutoverError{AccountID: "slow", Message: "总时间超时"}, gatewayproxyhealth.LatencyDimensionTotalTime, 100)
		}},
		{"total_time_no_signal", "total_time_timeout", func(l *v1DispatchLoop) bool {
			return l.settleTotalTimeCutoverError(context.Background(), &gatewaydispatch.NormalRouteTotalTimeTimeoutError{Message: "总时间超时"})
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			sink := &recordingFailureSink{}
			loop := newV1TestLoop(t, sink)
			loop.current.UsageContext.TrafficSource = "manual_account_test"
			obs := &chainCapturedObservability{}
			loop.c.observability = obs
			if !tt.run(loop) {
				t.Fatal("请求应已结算")
			}
			if len(obs.warns) != 1 || obs.warns[0].event != "gateway_dispatch_exhausted" || obs.warns[0].fields["failureReason"] != tt.want {
				t.Fatalf("warns = %+v, want failureReason %s", obs.warns, tt.want)
			}
			if len(sink.inputs) != 1 || sink.inputs[0].StatusCode != http.StatusServiceUnavailable || sink.inputs[0].RecordUsage == nil || *sink.inputs[0].RecordUsage {
				t.Fatalf("耗尽终态改变: %+v", sink.inputs)
			}
		})
	}
}
