package main

// T362/T363 复审 A-1/A-2 回归：成功侧清理（来源避让确认 + 上游桶恢复）只对完整
// 交付生效；已终态的上游流式读取中断/超时不得清除回避记录或桶条目，且必须在
// 链面结算点补记来源避让与共享上游桶。

import (
	"context"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

// recordingUpstreamHealthPort 记录 T363 端口的写入，仅实现 ProxyHealthPort。
type recordingUpstreamHealthPort struct {
	upstreamFailures  []string
	upstreamSuccesses []string
}

func (p *recordingUpstreamHealthPort) OrderAsync(context.Context, []gatewaydispatch.AccountCandidate, *gatewayrouting.GatewayAccountModelPriority) (gatewaydispatch.ProxyHealthOrder, error) {
	return gatewaydispatch.ProxyHealthOrder{}, nil
}

func (p *recordingUpstreamHealthPort) RecordFailureAsync(context.Context, gatewaydispatch.AccountCandidate, string) error {
	return nil
}

func (p *recordingUpstreamHealthPort) RecordUpstreamFailureAsync(_ context.Context, account gatewaydispatch.AccountCandidate, message string) error {
	p.upstreamFailures = append(p.upstreamFailures, account.ID+":"+message)
	return nil
}

func (p *recordingUpstreamHealthPort) RecordUpstreamSuccessAsync(_ context.Context, account gatewaydispatch.AccountCandidate) error {
	p.upstreamSuccesses = append(p.upstreamSuccesses, account.ID)
	return nil
}

func TestResponseHandlingDeliveredComplete(t *testing.T) {
	transportFailure := &gatewayresponse.StreamTransportFailure{Kind: "read_incomplete", Reason: "上游流式响应读取未完成"}
	cases := []struct {
		name       string
		handling   gatewayresponse.UpstreamResponseHandlingResult
		upstreamOK bool
		want       bool
	}{
		{"normal success", gatewayresponse.UpstreamResponseHandlingResult{}, true, true},
		{"media job success is terminal but delivered", gatewayresponse.UpstreamResponseHandlingResult{AlreadyFinalized: true, ProtocolValidatedSuccess: true}, true, true},
		{"2xx passthrough error is complete framing", gatewayresponse.UpstreamResponseHandlingResult{PassthroughUpstreamFailure: true}, true, true},
		{"2xx passthrough protocol error with payload is complete framing", gatewayresponse.UpstreamResponseHandlingResult{
			PassthroughUpstreamFailure: true,
			ErrorPayload:               gatewayproto.ErrorPayload{Code: "upstream_protocol_failure", Message: "上游返回失败终态"},
		}, true, true},
		{"complete non-2xx terminal is not delivery", gatewayresponse.UpstreamResponseHandlingResult{
			ErrorPayload: gatewayproto.ErrorPayload{Code: "upstream_error", Message: "上游 500"},
		}, false, false},
		{"error payload only protocol failure is not delivery", gatewayresponse.UpstreamResponseHandlingResult{
			ErrorPayload: gatewayproto.ErrorPayload{Code: "upstream_protocol_failure", Message: "上游返回空响应"},
		}, true, false},
		{"terminal stream failure", gatewayresponse.UpstreamResponseHandlingResult{AlreadyFinalized: true, TransportFailure: transportFailure}, true, false},
		{"terminal body failure", gatewayresponse.UpstreamResponseHandlingResult{AlreadyFinalized: true, ErrorCode: "upstream_response_error"}, true, false},
		{"gateway local failure", gatewayresponse.UpstreamResponseHandlingResult{GatewayLocalFailure: true}, true, false},
		{"retry verdict is not delivery", gatewayresponse.UpstreamResponseHandlingResult{RetryUpstream: true}, true, false},
	}
	for _, tc := range cases {
		if got := responseHandlingDeliveredComplete(tc.handling, tc.upstreamOK); got != tc.want {
			t.Fatalf("%s: delivered = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestSettleSuccessDeliverySideEffectsSkipsTerminalFailure 锁定 A-1：已终态失败
// 不能进入成功侧清理；同一函数在完整交付时仍正常清理。
func TestSettleSuccessDeliverySideEffectsSkipsTerminalFailure(t *testing.T) {
	loop, _ := w1LoopWithEngine(t, &w1FakeLocks{})
	avoidance, err := gatewayclientip.NewAvoidance(gatewayclientip.AvoidanceOptions{})
	if err != nil {
		t.Fatalf("NewAvoidance = %v", err)
	}
	defer avoidance.Close()
	loop.c.preauth.AccountAvoidance = avoidance
	loop.current.ActiveGatewaySettings = gatewayruntimecache.GatewaySettings{}
	health := &recordingUpstreamHealthPort{}
	loop.c.engine.ProxyHealth = health

	scope := gatewayclientip.AvoidanceScopeInput{SystemAccountID: "sys_1", APIKeyID: "key_1", ClientIP: "203.0.113.5"}
	accounts := []gatewayruntimecache.OpenAIAccountSecret{{ID: "acc_winner"}, {ID: "acc_other"}}
	for i := 0; i < 2; i++ {
		seed := avoidance.CreateAvoidanceTracker(scope)
		avoidance.RememberPendingFailure(seed, "acc_winner", "Winner", gatewayclientip.AccountFailure{ErrorPhase: "upstream_request"})
		avoidance.ConfirmAfterFinalFailure(seed, nil)
	}
	if ordered := avoidance.OrderAccountsByClientIPAccountAvoidance(accounts, scope, nil); !ordered.Applied {
		t.Fatalf("预置 acc_winner 避让未生效: %+v", ordered)
	}

	loop.current.ClientIPAccountAvoidance = avoidance.CreateAvoidanceTracker(scope)
	dispatched := gatewaydispatch.UpstreamDispatchResult{
		Account:  gatewaydispatch.AccountCandidate{ID: "acc_winner", Name: "Winner"},
		Response: gatewaydispatch.NewGatewayUpstreamResponseForTransform(200, nil, nil),
	}
	terminal := gatewayresponse.UpstreamResponseHandlingResult{
		AlreadyFinalized: true,
		TransportFailure: &gatewayresponse.StreamTransportFailure{Kind: "read_incomplete", Reason: "上游流式响应读取未完成"},
	}
	loop.settleSuccessDeliverySideEffects(context.Background(), loop.current, dispatched, terminal)
	if ordered := avoidance.OrderAccountsByClientIPAccountAvoidance(accounts, scope, nil); !ordered.Applied {
		t.Fatalf("终态读取中断不得清除获胜账户回避: %+v", ordered)
	}
	if len(health.upstreamSuccesses) != 0 {
		t.Fatalf("终态读取中断不得清理上游桶: %v", health.upstreamSuccesses)
	}

	// 完整交付：清理生效（闭包走同一路径）。
	loop.settleSuccessDeliverySideEffects(context.Background(), loop.current, dispatched, gatewayresponse.UpstreamResponseHandlingResult{})
	if ordered := avoidance.OrderAccountsByClientIPAccountAvoidance(accounts, scope, nil); ordered.Applied {
		t.Fatalf("完整交付应清除获胜账户回避: %+v", ordered)
	}
	if len(health.upstreamSuccesses) != 1 || health.upstreamSuccesses[0] != "acc_winner" {
		t.Fatalf("完整交付应清理上游桶: %v", health.upstreamSuccesses)
	}
}

// TestSettleCompleteNon2xxTerminalDoesNotClearSuccessState 锁定完整非 2xx 终态
// （AlreadyFinalized=false）不能进入成功侧清理：不得清除获胜账户已有回避，也不得
// 把待提交失败按 request_success 确认；应确认既有 pending 为最终失败。
func TestSettleCompleteNon2xxTerminalDoesNotClearSuccessState(t *testing.T) {
	loop, _ := w1LoopWithEngine(t, &w1FakeLocks{})
	avoidance, err := gatewayclientip.NewAvoidance(gatewayclientip.AvoidanceOptions{})
	if err != nil {
		t.Fatalf("NewAvoidance = %v", err)
	}
	defer avoidance.Close()
	loop.c.preauth.AccountAvoidance = avoidance
	loop.current.ActiveGatewaySettings = gatewayruntimecache.GatewaySettings{}
	loop.current.UsageContext.SystemAccountID = "sys_1"
	loop.current.UsageContext.APIKeyID = "key_1"
	loop.current.UsageContext.ClientIP = "203.0.113.5"
	loop.current.UsageContext.TrafficSource = "gateway"
	health := &recordingUpstreamHealthPort{}
	loop.c.engine.ProxyHealth = health
	capture := &recordingMetadataCapture{}
	loop.auditCapture = capture

	scope := gatewayclientip.AvoidanceScopeInput{SystemAccountID: "sys_1", APIKeyID: "key_1", ClientIP: "203.0.113.5"}
	accounts := []gatewayruntimecache.OpenAIAccountSecret{{ID: "acc_winner"}, {ID: "acc_other"}}
	for i := 0; i < 2; i++ {
		seed := avoidance.CreateAvoidanceTracker(scope)
		avoidance.RememberPendingFailure(seed, "acc_winner", "Winner", gatewayclientip.AccountFailure{ErrorPhase: "upstream_request"})
		avoidance.ConfirmAfterFinalFailure(seed, nil)
	}
	if ordered := avoidance.OrderAccountsByClientIPAccountAvoidance(accounts, scope, nil); !ordered.Applied {
		t.Fatalf("预置 acc_winner 避让未生效: %+v", ordered)
	}
	tracker := avoidance.CreateAvoidanceTracker(scope)
	avoidance.RememberPendingFailure(tracker, "acc_winner", "Winner", gatewayclientip.AccountFailure{
		ErrorPhase: "upstream_response", ErrorCode: "upstream_body_read_failed", ErrorMessage: "connection reset",
	})
	loop.current.ClientIPAccountAvoidance = tracker

	dispatched := gatewaydispatch.UpstreamDispatchResult{
		Account:  gatewaydispatch.AccountCandidate{ID: "acc_winner", Name: "Winner"},
		Response: gatewaydispatch.NewGatewayUpstreamResponseForTransform(500, nil, nil),
	}
	handling := gatewayresponse.UpstreamResponseHandlingResult{
		ErrorPayload: gatewayproto.ErrorPayload{Code: "upstream_error", Message: "上游 500"},
	}
	loop.settleTerminalResponseClientIPAvoidance(context.Background(), loop.current, dispatched, handling)
	loop.settleSuccessDeliverySideEffects(context.Background(), loop.current, dispatched, handling)

	if len(tracker.PendingFailures) != 0 {
		t.Fatalf("完整非 2xx 终态应确认 pending: %+v", tracker.PendingFailures)
	}
	if ordered := avoidance.OrderAccountsByClientIPAccountAvoidance(accounts, scope, nil); !ordered.Applied {
		t.Fatalf("非 2xx 终态不得清除获胜账户既有回避: %+v", ordered)
	}
	if metadata := capture.byLabel("client_ip_account_avoidance_update"); metadata == nil ||
		metadata["reason"] != "terminal_response_failure" {
		t.Fatalf("非 2xx 终态确认原因应为最终失败: %+v", metadata)
	}
	if len(health.upstreamSuccesses) != 0 {
		t.Fatalf("非 2xx 终态不得清理上游桶: %v", health.upstreamSuccesses)
	}
}

// TestRecordStreamTransportFailureWithoutConfirm 锁定 pre-commit 重试臂：
// RetryUpstream + TransportFailure 只写待确认列表与共享桶，不确认（请求继续）。
func TestRecordStreamTransportFailureWithoutConfirm(t *testing.T) {
	loop, _ := w1LoopWithEngine(t, &w1FakeLocks{})
	avoidance, err := gatewayclientip.NewAvoidance(gatewayclientip.AvoidanceOptions{})
	if err != nil {
		t.Fatalf("NewAvoidance = %v", err)
	}
	defer avoidance.Close()
	loop.c.preauth.AccountAvoidance = avoidance
	loop.current.ActiveGatewaySettings = gatewayruntimecache.GatewaySettings{}
	health := &recordingUpstreamHealthPort{}
	loop.c.engine.ProxyHealth = health
	scope := gatewayclientip.AvoidanceScopeInput{SystemAccountID: "sys_1", APIKeyID: "key_1", ClientIP: "203.0.113.5"}
	loop.current.ClientIPAccountAvoidance = avoidance.CreateAvoidanceTracker(scope)
	dispatched := gatewaydispatch.UpstreamDispatchResult{
		Account:     gatewaydispatch.AccountCandidate{ID: "acc_1", Name: "Acc 1"},
		UpstreamURL: "https://upstream.example/v1/chat/completions",
	}
	handling := gatewayresponse.UpstreamResponseHandlingResult{
		RetryUpstream:    true,
		TransportFailure: &gatewayresponse.StreamTransportFailure{Kind: "read_incomplete", Reason: "上游流式响应读取未完成"},
	}
	loop.recordStreamTransportFailure(context.Background(), loop.current, dispatched, handling)
	if len(health.upstreamFailures) != 1 || health.upstreamFailures[0] != "acc_1:upstream_transport_failure" {
		t.Fatalf("共享桶记录 = %v", health.upstreamFailures)
	}
	tracker := loop.current.ClientIPAccountAvoidance.(*gatewayclientip.AvoidanceTracker)
	if len(tracker.PendingFailures) != 1 || tracker.PendingFailures[0].AccountID != "acc_1" {
		t.Fatalf("待确认失败应在请求内保留: %+v", tracker.PendingFailures)
	}
	if ordered := avoidance.OrderAccountsByClientIPAccountAvoidance([]gatewayruntimecache.OpenAIAccountSecret{{ID: "acc_1"}}, scope, nil); ordered.Applied {
		t.Fatalf("pre-commit 重试臂不得提前确认: %+v", ordered)
	}
}

// TestSettleTerminalStreamTransportFailureRecordsAndConfirms 锁定 A-2：已终态
// 的流式读取中断要写入共享上游桶并在最终失败结算确认来源避让；诊断流量不记。
func TestSettleTerminalStreamTransportFailureRecordsAndConfirms(t *testing.T) {
	loop, _ := w1LoopWithEngine(t, &w1FakeLocks{})
	avoidance, err := gatewayclientip.NewAvoidance(gatewayclientip.AvoidanceOptions{})
	if err != nil {
		t.Fatalf("NewAvoidance = %v", err)
	}
	defer avoidance.Close()
	loop.c.preauth.AccountAvoidance = avoidance
	loop.current.ActiveGatewaySettings = gatewayruntimecache.GatewaySettings{}
	health := &recordingUpstreamHealthPort{}
	loop.c.engine.ProxyHealth = health
	scope := gatewayclientip.AvoidanceScopeInput{SystemAccountID: "sys_1", APIKeyID: "key_1", ClientIP: "203.0.113.5"}
	accounts := []gatewayruntimecache.OpenAIAccountSecret{{ID: "acc_1"}, {ID: "acc_2"}}
	dispatched := gatewaydispatch.UpstreamDispatchResult{
		Account:     gatewaydispatch.AccountCandidate{ID: "acc_1", Name: "Acc 1"},
		UpstreamURL: "https://upstream.example/v1/messages",
	}
	handling := gatewayresponse.UpstreamResponseHandlingResult{
		AlreadyFinalized: true,
		ErrorCode:        "stream_read_incomplete",
		TransportFailure: &gatewayresponse.StreamTransportFailure{Kind: "read_incomplete", Reason: "上游流式响应读取未完成"},
	}
	// 两次终态读取中断（两次请求）达到回避阈值；每次都必须写桶。
	for i := 0; i < 2; i++ {
		loop.current.ClientIPAccountAvoidance = avoidance.CreateAvoidanceTracker(scope)
		loop.settleTerminalStreamTransportFailure(context.Background(), loop.current, dispatched, handling)
	}
	if len(health.upstreamFailures) != 2 {
		t.Fatalf("终态读取中断应每次写入共享桶: %v", health.upstreamFailures)
	}
	for _, record := range health.upstreamFailures {
		if record != "acc_1:upstream_transport_failure" {
			t.Fatalf("共享桶记录 = %q", record)
		}
	}
	if ordered := avoidance.OrderAccountsByClientIPAccountAvoidance(accounts, scope, nil); !ordered.Applied ||
		len(ordered.AvoidedAccountIDs) != 1 || ordered.AvoidedAccountIDs[0] != "acc_1" {
		t.Fatalf("两次终态读取中断应确认来源避让: %+v", ordered)
	}

	// 诊断流量：不写桶、不记账、不确认。
	diagnostic := &gatewaypreauth.DispatchContext{}
	diagnostic.UsageContext.TrafficSource = "manual_account_test"
	diagnostic.ClientIPAccountAvoidance = avoidance.CreateAvoidanceTracker(gatewayclientip.AvoidanceScopeInput{
		SystemAccountID: "sys_diag", APIKeyID: "key_diag", ClientIP: "203.0.113.9",
	})
	loop.settleTerminalStreamTransportFailure(context.Background(), diagnostic, dispatched, handling)
	if len(health.upstreamFailures) != 2 {
		t.Fatalf("诊断流量不得写共享桶: %v", health.upstreamFailures)
	}
}
