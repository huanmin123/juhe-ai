package main

// T372 回归：客户端取消/下游断开与 writableEnded 早退不得把请求级待确认来源失败
// 按最终失败确认；正常终态失败与墙钟 503 已写出仍照常确认（不得用裸 ctx.Err()
// 守卫终态确认），派发阶段 abort 与响应阶段取消同语义。

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproto"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

func newT372Loop(t *testing.T) (
	*v1DispatchLoop,
	*gatewayclientip.Avoidance,
	*gatewayclientip.AvoidanceTracker,
	*recordingMetadataCapture,
	*bytes.Buffer,
	*recordingFailureSink,
) {
	t.Helper()
	sink := &recordingFailureSink{}
	capture := &recordingMetadataCapture{}
	logs := &bytes.Buffer{}
	observability := newSlogObservability(slog.New(slog.NewTextHandler(logs, nil)), gatewaypreauth.SystemClock{})
	avoidance := mustAvoidance(t)
	service := &gatewaypreauth.Service{
		Responses:        sink,
		Observability:    observability,
		Clock:            gatewaypreauth.SystemClock{},
		AccountAvoidance: avoidance,
	}
	chain := &gatewayChain{preauth: service, observability: observability}
	loop := newV1TestLoop(t, sink)
	loop.c = chain
	loop.auditCapture = capture
	loop.current.UsageContext.SystemAccountID = "sys_1"
	loop.current.UsageContext.ClientIP = "203.0.113.9"
	loop.current.UsageContext.TrafficSource = "gateway"
	tracker := avoidance.CreateAvoidanceTracker(gatewayclientip.AvoidanceScopeInput{
		SystemAccountID: "sys_1",
		APIKeyID:        "key_1",
		ClientIP:        "203.0.113.9",
	})
	loop.current.ClientIPAccountAvoidance = tracker
	return loop, avoidance, tracker, capture, logs, sink
}

func seedT372TransportPending(avoidance *gatewayclientip.Avoidance, tracker *gatewayclientip.AvoidanceTracker, accountID string) {
	avoidance.RememberPendingFailure(tracker, accountID, "账户"+accountID, gatewayclientip.AccountFailure{
		ErrorPhase:   "upstream_response",
		ErrorCode:    "upstream_body_read_failed",
		ErrorMessage: "connection reset by peer",
	})
}

// TestT372TransportFailureThenClientCancelDoesNotConfirm 锁定「先传输失败、后
// 客户端取消」：已登记的待确认 transport failure 不确认、不落长期回避条目，
// 显式丢弃并留痕。
func TestT372TransportFailureThenClientCancelDoesNotConfirm(t *testing.T) {
	loop, avoidance, tracker, capture, logs, _ := newT372Loop(t)
	seedT372TransportPending(avoidance, tracker, "acc_transport")

	dispatched := gatewaydispatch.UpstreamDispatchResult{
		Account: gatewaydispatch.AccountCandidate{ID: "acc_next", Name: "账户next"},
	}
	loop.settleTerminalResponseClientIPAvoidance(context.Background(), loop.current, dispatched,
		gatewayresponse.UpstreamResponseHandlingResult{
			AlreadyFinalized:    true,
			GatewayLocalFailure: true,
			ErrorCode:           "downstream_connection_closed",
		})

	if len(tracker.PendingFailures) != 0 {
		t.Fatalf("客户端取消必须丢弃待确认失败: %+v", tracker.PendingFailures)
	}
	if row, ok := avoidanceRow(avoidance, "acc_transport"); ok {
		t.Fatalf("客户端取消不得把传输失败确认进来源回避: %+v", row)
	}
	if metadata := capture.byLabel("client_ip_account_avoidance_pending_discarded"); metadata == nil {
		t.Fatal("丢弃 pending 缺少审计元数据")
	} else if metadata["reason"] != "downstream_connection_closed" {
		t.Fatalf("discard reason = %v", metadata["reason"])
	}
	if metadata := capture.byLabel("client_ip_account_avoidance_update"); metadata != nil {
		t.Fatalf("客户端取消不得确认来源回避: %+v", metadata)
	}
	if !bytes.Contains(logs.Bytes(), []byte("gateway_client_ip_account_avoidance_pending_discarded")) {
		t.Fatalf("丢弃 pending 缺少显式日志: %s", logs.String())
	}
}

func TestT372TerminalStreamTransportFailureRejectsCancelledHandling(t *testing.T) {
	loop, avoidance, tracker, capture, _, _ := newT372Loop(t)
	seedT372TransportPending(avoidance, tracker, "acc_transport")
	dispatched := gatewaydispatch.UpstreamDispatchResult{
		Account: gatewaydispatch.AccountCandidate{ID: "acc_transport", Name: "账户transport"},
	}
	loop.settleTerminalStreamTransportFailure(context.Background(), loop.current, dispatched,
		gatewayresponse.UpstreamResponseHandlingResult{
			AlreadyFinalized: true,
			ErrorCode:        "downstream_connection_closed",
			TransportFailure: &gatewayresponse.StreamTransportFailure{
				Kind:   "read_incomplete",
				Reason: "读中断",
			},
		})
	if len(tracker.PendingFailures) != 0 {
		t.Fatalf("取消形状不得确认/保留待提交失败: %+v", tracker.PendingFailures)
	}
	if row, ok := avoidanceRow(avoidance, "acc_transport"); ok {
		t.Fatalf("取消形状不得写入来源回避: %+v", row)
	}
	if metadata := capture.byLabel("client_ip_account_avoidance_pending_discarded"); metadata == nil {
		t.Fatal("取消形状缺少丢弃元数据")
	}
}

// TestT372ChainResponseCancelMarksDownstreamClosed 锁定链面响应管道取消形状：
// 返回可识别的 downstream_connection_closed，不补记本次读取失败，随后终态结算
// 丢弃早先已登记的 transport pending 且不确认。
func TestT372ChainResponseCancelMarksDownstreamClosed(t *testing.T) {
	h := newNonStreamFailureHarness(t)
	seedT372TransportPending(h.avoidance, h.tracker, "acc_prior")
	request := bodyAttachedRequest(t, http.MethodPost, "/v1/chat/completions",
		`{"model":"gpt-test","messages":[]}`)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	request.HTTP = request.HTTP.WithContext(ctx)
	recorder := httptest.NewRecorder()
	res := gatewaypreauth.NewTrackingWriter(recorder)
	candidate := gatewaydispatch.AccountCandidate{
		ID: "acc_cancel", Name: "账户取消", VendorCode: "gpt",
		BaseURL: "https://upstream.example", SystemAccountID: "sys_1",
	}
	dispatched := gatewaydispatch.UpstreamDispatchResult{
		Account:          candidate,
		UpstreamURL:      "https://upstream.example/v1/chat/completions",
		AttemptStartedAt: time.Now().UnixMilli(),
		Response: gatewaydispatch.NewGatewayUpstreamResponseForTransform(http.StatusOK,
			http.Header{"Content-Type": []string{"application/json"}},
			&nonStreamFailureBody{err: errors.New("connection reset")}),
	}
	handling := h.loop.c.handleUpstreamResponse(request, res, h.loop.auditCapture, h.loop.current, dispatched,
		h.loop.startedAt, gatewayruntimecache.GatewaySettings{}, requestBudgets{}, nil)
	if handling.ErrorCode != "downstream_connection_closed" ||
		!handling.AlreadyFinalized || !handling.GatewayLocalFailure {
		t.Fatalf("响应阶段客户端取消形状不符: %+v", handling)
	}
	if len(h.health.upstreamFailures) != 0 {
		t.Fatalf("客户端取消不得补记读取失败: %v", h.health.upstreamFailures)
	}
	if len(h.tracker.PendingFailures) != 1 {
		t.Fatalf("既有 pending 在终态结算前应保留: %+v", h.tracker.PendingFailures)
	}
	h.loop.settleTerminalResponseClientIPAvoidance(context.Background(), h.loop.current, dispatched, handling)
	if len(h.tracker.PendingFailures) != 0 {
		t.Fatalf("终态结算应丢弃 pending: %+v", h.tracker.PendingFailures)
	}
	if row, ok := avoidanceRow(h.avoidance, "acc_prior"); ok {
		t.Fatalf("先传输失败后客户端取消不得确认来源回避: %+v", row)
	}
}

func TestT372TerminalFinalFailureStillConfirms(t *testing.T) {
	t.Run("normal_terminal_failure", func(t *testing.T) {
		loop, avoidance, tracker, capture, _, _ := newT372Loop(t)
		seedT372TransportPending(avoidance, tracker, "acc_normal")
		loop.settleTerminalResponseClientIPAvoidance(context.Background(), loop.current,
			gatewaydispatch.UpstreamDispatchResult{Account: gatewaydispatch.AccountCandidate{ID: "acc_other"}},
			gatewayresponse.UpstreamResponseHandlingResult{
				AlreadyFinalized:    true,
				GatewayLocalFailure: true,
			})
		row, ok := avoidanceRow(avoidance, "acc_normal")
		if !ok || row.FailureCount != 1 {
			t.Fatalf("正常终态失败应确认待提交失败: %+v ok=%v", row, ok)
		}
		if len(tracker.PendingFailures) != 0 {
			t.Fatalf("确认后待提交列表应为空: %+v", tracker.PendingFailures)
		}
		if metadata := capture.byLabel("client_ip_account_avoidance_update"); metadata == nil ||
			metadata["reason"] != "terminal_response_failure" {
			t.Fatalf("正常终态确认元数据不符: %+v", metadata)
		}
	})

	t.Run("wall_budget_503_with_cancelled_context", func(t *testing.T) {
		loop, avoidance, tracker, capture, _, _ := newT372Loop(t)
		seedT372TransportPending(avoidance, tracker, "acc_wall")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		// 墙钟 503 已写出时请求上下文可能已取消；终态确认只认可识别终止
		// ErrorCode，不得因裸 ctx.Err() 跳过确认。
		loop.settleTerminalResponseClientIPAvoidance(ctx, loop.current,
			gatewaydispatch.UpstreamDispatchResult{Account: gatewaydispatch.AccountCandidate{ID: "acc_other"}},
			gatewayresponse.UpstreamResponseHandlingResult{
				AlreadyFinalized: true,
				ErrorCode:        gatewayresponse.GatewayRequestWallBudgetExhaustedCode,
			})
		row, ok := avoidanceRow(avoidance, "acc_wall")
		if !ok || row.FailureCount != 1 {
			t.Fatalf("墙钟 503 已写出应照常确认: %+v ok=%v", row, ok)
		}
		if metadata := capture.byLabel("client_ip_account_avoidance_update"); metadata == nil ||
			metadata["reason"] != "terminal_response_failure" {
			t.Fatalf("墙钟确认元数据不符: %+v", metadata)
		}
	})
}

func TestT372DispatchAbortDiscardsPendingWithoutConfirming(t *testing.T) {
	t.Run("dispatch_abort_error", func(t *testing.T) {
		loop, avoidance, tracker, capture, _, sink := newT372Loop(t)
		seedT372TransportPending(avoidance, tracker, "acc_dispatch")
		if settled := loop.settleDispatchError(context.Background(),
			&gatewaydispatch.UpstreamRequestAbortedError{Message: "下游连接已关闭"}); !settled {
			t.Fatal("派发 abort 必须结算请求")
		}
		if len(sink.inputs) != 0 {
			t.Fatalf("派发 abort 不得渲染响应: %+v", sink.inputs)
		}
		if len(tracker.PendingFailures) != 0 {
			t.Fatalf("派发 abort 必须丢弃待确认失败: %+v", tracker.PendingFailures)
		}
		if row, ok := avoidanceRow(avoidance, "acc_dispatch"); ok {
			t.Fatalf("派发 abort 不得确认来源回避: %+v", row)
		}
		if metadata := capture.byLabel("client_ip_account_avoidance_pending_discarded"); metadata == nil ||
			metadata["reason"] != "request_aborted" {
			t.Fatalf("派发 abort 丢弃元数据不符: %+v", metadata)
		}
	})

	t.Run("cancelled_context_known_error_path", func(t *testing.T) {
		loop, avoidance, tracker, capture, _, _ := newT372Loop(t)
		seedT372TransportPending(avoidance, tracker, "acc_ctx")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if settled := loop.settleDispatchError(ctx, &gatewaydispatch.UpstreamRequestAbortedError{Message: "请求已取消"}); !settled {
			t.Fatal("取消上下文派发错误必须结算请求")
		}
		if len(tracker.PendingFailures) != 0 {
			t.Fatalf("取消上下文必须丢弃待确认失败: %+v", tracker.PendingFailures)
		}
		if row, ok := avoidanceRow(avoidance, "acc_ctx"); ok {
			t.Fatalf("取消上下文不得确认来源回避: %+v", row)
		}
		if metadata := capture.byLabel("client_ip_account_avoidance_pending_discarded"); metadata == nil ||
			metadata["reason"] != "request_aborted" {
			t.Fatalf("取消上下文丢弃元数据不符: %+v", metadata)
		}
	})

	t.Run("cancelled_context_wall_error_discards_pending", func(t *testing.T) {
		loop, avoidance, tracker, capture, _, _ := newT372Loop(t)
		seedT372TransportPending(avoidance, tracker, "acc_wall_ctx")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		// 派发阶段 ctx 已取消：已知错误路径先按客户端中止收尾并丢弃 pending，
		// 不进入墙钟交接确认分支（与响应阶段已写出终态确认口径不同）。
		if settled := loop.settleDispatchError(ctx, &gatewaydispatch.GatewayRequestWallBudgetExhaustedError{
			BudgetKind: gatewaydispatch.WallBudgetKindWall,
		}); !settled {
			t.Fatal("取消上下文的墙钟错误必须结算请求")
		}
		if len(tracker.PendingFailures) != 0 {
			t.Fatalf("取消上下文必须丢弃待确认失败: %+v", tracker.PendingFailures)
		}
		if row, ok := avoidanceRow(avoidance, "acc_wall_ctx"); ok {
			t.Fatalf("取消上下文不得确认来源回避: %+v", row)
		}
		if metadata := capture.byLabel("client_ip_account_avoidance_pending_discarded"); metadata == nil ||
			metadata["reason"] != "request_aborted" {
			t.Fatalf("取消上下文丢弃元数据不符: %+v", metadata)
		}
	})
}

func TestT372DispatchWallTerminalConfirmsPending(t *testing.T) {
	cases := []struct {
		name       string
		budgetKind string
		streaming  bool
	}{
		{name: "coordination_handoff", budgetKind: gatewaydispatch.WallBudgetKindCoordination},
		{name: "wall_503_fallback", budgetKind: gatewaydispatch.WallBudgetKindWall},
		{name: "coordination_streaming_disconnect", budgetKind: gatewaydispatch.WallBudgetKindCoordination, streaming: true},
		{name: "wall_streaming_disconnect", budgetKind: gatewaydispatch.WallBudgetKindWall, streaming: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			loop, avoidance, tracker, capture, _, sink := newT372Loop(t)
			seedT372TransportPending(avoidance, tracker, "acc_wall_dispatch")
			if tc.streaming {
				loop.req = switchTargetRequest(t, "/v1/chat/completions",
					`{"model":"gpt-test","stream":true}`, "gpt-test", true)
				conn := &interruptFakeConn{}
				fake := &interruptFakeWriter{conn: conn, sink: &strings.Builder{}}
				loop.res = gatewaypreauth.NewTrackingWriter(fake)
			}
			settled := loop.settleDispatchError(context.Background(),
				&gatewaydispatch.GatewayRequestWallBudgetExhaustedError{
					BudgetKind:      tc.budgetKind,
					WallRemainingMs: 10,
				})
			if !settled {
				t.Fatal("墙钟派发错误必须结算请求")
			}
			if tc.streaming {
				if len(sink.inputs) != 0 {
					t.Fatalf("流式交接断连不得再写 503: %+v", sink.inputs)
				}
				if metadata := capture.byLabel("gateway_client_handoff_transport"); metadata == nil ||
					metadata["handoff"] != "stream_committed_disconnect" {
					t.Fatalf("流式交接断连元数据不符: %+v", metadata)
				}
			} else if len(sink.inputs) != 1 {
				t.Fatalf("非流式交接应渲染 503 回退: %+v", sink.inputs)
			}
			row, ok := avoidanceRow(avoidance, "acc_wall_dispatch")
			if !ok || row.FailureCount != 1 {
				t.Fatalf("墙钟终态出口应确认既有待提交失败: %+v ok=%v", row, ok)
			}
			if len(tracker.PendingFailures) != 0 {
				t.Fatalf("确认后待提交列表应为空: %+v", tracker.PendingFailures)
			}
			if metadata := capture.byLabel("client_ip_account_avoidance_update"); metadata == nil ||
				metadata["reason"] != "gateway_failure_response" {
				t.Fatalf("墙钟确认元数据不符: %+v", metadata)
			}
		})
	}
}

func TestT372ErrorPayloadProtocolFailureConfirmsPending(t *testing.T) {
	t.Run("empty_body_protocol_failure", func(t *testing.T) {
		loop, avoidance, tracker, capture, _, _ := newT372Loop(t)
		seedT372TransportPending(avoidance, tracker, "acc_protocol")
		loop.settleTerminalResponseClientIPAvoidance(context.Background(), loop.current,
			gatewaydispatch.UpstreamDispatchResult{
				Account:  gatewaydispatch.AccountCandidate{ID: "acc_other"},
				Response: gatewaydispatch.NewGatewayUpstreamResponseForTransform(204, nil, nil),
			},
			gatewayresponse.UpstreamResponseHandlingResult{
				AlreadyFinalized: false,
				ErrorPayload:     gatewayproto.ErrorPayload{Code: "upstream_protocol_failure", Message: "上游返回空响应"},
			})
		row, ok := avoidanceRow(avoidance, "acc_protocol")
		if !ok || row.FailureCount != 1 {
			t.Fatalf("ErrorPayload-only 协议失败应确认待提交失败: %+v ok=%v", row, ok)
		}
		if len(tracker.PendingFailures) != 0 {
			t.Fatalf("确认后待提交列表应为空: %+v", tracker.PendingFailures)
		}
		if metadata := capture.byLabel("client_ip_account_avoidance_update"); metadata == nil ||
			metadata["reason"] != "terminal_response_failure" {
			t.Fatalf("ErrorPayload-only 确认元数据不符: %+v", metadata)
		}
	})

	t.Run("passthrough_2xx_business_error_stays_success", func(t *testing.T) {
		loop, avoidance, tracker, capture, _, _ := newT372Loop(t)
		seedT372TransportPending(avoidance, tracker, "acc_passthrough")
		dispatched := gatewaydispatch.UpstreamDispatchResult{
			Account:  gatewaydispatch.AccountCandidate{ID: "acc_other"},
			Response: gatewaydispatch.NewGatewayUpstreamResponseForTransform(200, nil, nil),
		}
		handling := gatewayresponse.UpstreamResponseHandlingResult{
			AlreadyFinalized:           false,
			PassthroughUpstreamFailure: true,
			ErrorPayload:               gatewayproto.ErrorPayload{Code: "upstream_protocol_failure", Message: "业务错误"},
		}
		loop.settleTerminalResponseClientIPAvoidance(context.Background(), loop.current, dispatched, handling)
		if len(tracker.PendingFailures) != 1 {
			t.Fatalf("失败终态结算不得确认透传 2xx 的其余 pending（留给成功侧）: %+v", tracker.PendingFailures)
		}
		if metadata := capture.byLabel("client_ip_account_avoidance_update"); metadata != nil {
			t.Fatalf("失败终态结算不得为透传 2xx 写失败确认元数据: %+v", metadata)
		}
		// 完整生产路径会继续执行成功侧结算：按 request_success 确认其余 pending。
		loop.settleSuccessDeliverySideEffects(context.Background(), loop.current, dispatched, handling)
		if len(tracker.PendingFailures) != 0 {
			t.Fatalf("透传 2xx 成功侧结算应确认其余 pending: %+v", tracker.PendingFailures)
		}
		if metadata := capture.byLabel("client_ip_account_avoidance_update"); metadata == nil ||
			metadata["reason"] != "request_success" {
			t.Fatalf("透传 2xx 成功侧确认元数据不符: %+v", metadata)
		}
	})
}

func TestT372WritableEndedRetryEarlyReturnDiscardsPending(t *testing.T) {
	loop, avoidance, tracker, capture, logs, sink := newT372Loop(t)
	seedT372TransportPending(avoidance, tracker, "acc_writable")
	loop.res.End()

	settled := loop.settleResponseStreamServerRetry(context.Background(),
		gatewaydispatch.UpstreamDispatchResult{
			Account: gatewaydispatch.AccountCandidate{ID: "acc_retry", Name: "账户retry"},
		},
		gatewayresponse.UpstreamResponseHandlingResult{
			RetryUpstream: true,
			RetryReason:   gatewayresponse.StreamServerRetryPreCommitStreamFailure,
		})
	if !settled {
		t.Fatal("writableEnded 早退必须结算请求")
	}
	if len(tracker.PendingFailures) != 0 {
		t.Fatalf("writableEnded 早退必须显式丢弃 pending: %+v", tracker.PendingFailures)
	}
	if row, ok := avoidanceRow(avoidance, "acc_writable"); ok {
		t.Fatalf("writableEnded 早退不得确认来源回避: %+v", row)
	}
	if len(sink.inputs) != 0 {
		t.Fatalf("writableEnded 早退不得再渲染响应: %+v", sink.inputs)
	}
	if metadata := capture.byLabel("client_ip_account_avoidance_pending_discarded"); metadata == nil ||
		metadata["reason"] != "writable_ended" {
		t.Fatalf("writableEnded 丢弃元数据不符: %+v", metadata)
	}
	if !bytes.Contains(logs.Bytes(), []byte("gateway_client_ip_account_avoidance_pending_discarded")) {
		t.Fatalf("writableEnded 早退缺少显式丢弃日志: %s", logs.String())
	}
}
