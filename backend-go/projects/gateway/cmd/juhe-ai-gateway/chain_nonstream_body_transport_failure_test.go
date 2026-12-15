package main

// T370 回归：非流式响应体读取中断/空闲超时在链面兜底 503 路径记录来源待确认
// 失败与共享上游桶；完整非 2xx、协议失败、诊断流量与客户端取消不记录，且既有
// 503 状态与固定文案保持不变。

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproxyhealth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
)

type nonStreamFailureBody struct{ err error }

func (b *nonStreamFailureBody) Read([]byte) (int, error) { return 0, b.err }
func (b *nonStreamFailureBody) Close() error             { return nil }

type nonStreamFailureHarness struct {
	loop      *v1DispatchLoop
	avoidance *gatewayclientip.Avoidance
	tracker   *gatewayclientip.AvoidanceTracker
	health    *recordingUpstreamHealthPort
	service   *gatewayproxyhealth.ProxyHealthService
}

func newNonStreamFailureHarness(t *testing.T) *nonStreamFailureHarness {
	t.Helper()
	loop := newV1TestLoop(t, &recordingFailureSink{})
	avoidance := mustAvoidance(t)
	loop.current.UsageContext.SystemAccountID = "sys_1"
	loop.current.UsageContext.APIKeyID = "key_1"
	loop.current.UsageContext.ClientIP = "203.0.113.9"
	loop.current.UsageContext.TrafficSource = "gateway"
	loop.current.ActiveGatewaySettings = gatewayruntimecache.GatewaySettings{}
	loop.c.preauth.AccountAvoidance = avoidance
	tracker := avoidance.CreateAvoidanceTracker(gatewayclientip.AvoidanceScopeInput{
		SystemAccountID: "sys_1",
		APIKeyID:        "key_1",
		ClientIP:        "203.0.113.9",
	})
	loop.current.ClientIPAccountAvoidance = tracker
	loop.auditCapture = preauthAuditCapture{inner: &gatewayusage.AuditCaptureContext{}}
	health := &recordingUpstreamHealthPort{}
	loop.c.engine = &gatewaydispatch.Engine{ProxyHealth: health}
	return &nonStreamFailureHarness{loop: loop, avoidance: avoidance, tracker: tracker, health: health}
}

func (h *nonStreamFailureHarness) call(t *testing.T, accountID string, body io.ReadCloser, contentType string) (int, string, gatewayresponseHandling) {
	t.Helper()
	request := bodyAttachedRequest(t, http.MethodPost, "/v1/chat/completions",
		`{"model":"gpt-test","messages":[]}`)
	recorder := httptest.NewRecorder()
	res := gatewaypreauth.NewTrackingWriter(recorder)
	candidate := gatewaydispatch.AccountCandidate{
		ID:              accountID,
		Name:            "账户" + accountID,
		VendorCode:      "gpt",
		BaseURL:         "https://upstream.example",
		SystemAccountID: "sys_1",
	}
	dispatched := gatewaydispatch.UpstreamDispatchResult{
		Account:          candidate,
		UpstreamURL:      "https://upstream.example/v1/chat/completions",
		AttemptStartedAt: time.Now().UnixMilli(),
		Response: gatewaydispatch.NewGatewayUpstreamResponseForTransform(http.StatusOK,
			http.Header{"Content-Type": []string{contentType}}, body),
	}
	handling := h.loop.c.handleUpstreamResponse(request, res, h.loop.auditCapture, h.loop.current, dispatched,
		h.loop.startedAt, gatewayruntimecache.GatewaySettings{}, requestBudgets{}, nil)
	return recorder.Code, recorder.Body.String(), gatewayresponseHandling{
		AlreadyFinalized:    handling.AlreadyFinalized,
		GatewayLocalFailure: handling.GatewayLocalFailure,
		ErrorCode:           handling.ErrorCode,
	}
}

// gatewayresponseHandling 仅提取本测试断言需要的 handling 字段，避免把
// gatewayresponse 包类型扩散到测试辅助签名。
type gatewayresponseHandling struct {
	AlreadyFinalized    bool
	GatewayLocalFailure bool
	ErrorCode           string
}

func TestNonStreamBodyReadFailureRecordsAvoidanceAndBucket(t *testing.T) {
	h := newNonStreamFailureHarness(t)
	code, body, handling := h.call(t, "acc_1",
		&nonStreamFailureBody{err: errors.New("connection reset by peer")}, "application/json")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "上游暂时不可用，请重试") {
		t.Fatalf("固定 503 契约变化: code=%d body=%s", code, body)
	}
	if !handling.AlreadyFinalized || !handling.GatewayLocalFailure {
		t.Fatalf("既有 neutral 结算形状变化: %+v", handling)
	}
	if len(h.tracker.PendingFailures) != 1 {
		t.Fatalf("读取中断应写入来源待确认失败: %+v", h.tracker.PendingFailures)
	}
	failure := h.tracker.PendingFailures[0]
	if failure.AccountID != "acc_1" || failure.ErrorCode != "upstream_body_read_failed" || failure.ErrorPhase != "upstream_response" {
		t.Fatalf("待确认失败归因不符: %+v", failure)
	}
	if len(h.health.upstreamFailures) != 1 || h.health.upstreamFailures[0] != "acc_1:upstream_transport_failure" {
		t.Fatalf("共享上游桶记录缺失: %v", h.health.upstreamFailures)
	}
	// 终态失败结算确认待提交列表；两次失败达到来源回避阈值。
	h.loop.confirmClientIPAccountAvoidanceAfterFinalFailure(context.Background(), h.loop.current, "terminal_response_failure")
	if len(h.tracker.PendingFailures) != 0 {
		t.Fatalf("终态确认应清空待提交列表: %+v", h.tracker.PendingFailures)
	}
	code, _, _ = h.call(t, "acc_1", &nonStreamFailureBody{err: errors.New("connection reset by peer")}, "application/json")
	if code != http.StatusServiceUnavailable {
		t.Fatalf("第二次失败仍应返回固定 503: %d", code)
	}
	h.loop.confirmClientIPAccountAvoidanceAfterFinalFailure(context.Background(), h.loop.current, "terminal_response_failure")
	row, ok := avoidanceRow(h.avoidance, "acc_1")
	if !ok || row.FailureCount != 2 || !row.Active {
		t.Fatalf("两次非流式读取中断应触发来源回避: %+v ok=%v", row, ok)
	}
}

func TestNonStreamBodyTimeoutRecordsTransportFailure(t *testing.T) {
	h := newNonStreamFailureHarness(t)
	code, body, _ := h.call(t, "acc_1",
		&nonStreamFailureBody{err: &gatewaydispatch.UpstreamRequestTimeoutError{Message: "body idle"}},
		"application/json")
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "上游暂时不可用，请重试") {
		t.Fatalf("固定 503 契约变化: code=%d body=%s", code, body)
	}
	if len(h.tracker.PendingFailures) != 1 {
		t.Fatalf("响应体超时应写入来源待确认失败: %+v", h.tracker.PendingFailures)
	}
	failure := h.tracker.PendingFailures[0]
	if failure.ErrorCode != "upstream_body_timeout" || !strings.Contains(failure.ErrorMessage, "上游响应体空闲超时") {
		t.Fatalf("超时归因不符: %+v", failure)
	}
	if len(h.health.upstreamFailures) != 1 {
		t.Fatalf("响应体超时应写共享上游桶: %v", h.health.upstreamFailures)
	}
}

func TestNonStreamBodyFailureTwoAccountsTriggerSharedBucketAvoidance(t *testing.T) {
	sink := &recordingFailureSink{}
	loop := newV1TestLoop(t, sink)
	avoidance := mustAvoidance(t)
	loop.c.preauth.AccountAvoidance = avoidance
	loop.current.UsageContext.SystemAccountID = "sys_1"
	loop.current.UsageContext.APIKeyID = "key_1"
	loop.current.UsageContext.ClientIP = "203.0.113.9"
	loop.current.UsageContext.TrafficSource = "gateway"
	loop.current.ActiveGatewaySettings = gatewayruntimecache.GatewaySettings{}
	loop.current.ClientIPAccountAvoidance = avoidance.CreateAvoidanceTracker(gatewayclientip.AvoidanceScopeInput{
		SystemAccountID: "sys_1", APIKeyID: "key_1", ClientIP: "203.0.113.9",
	})
	loop.auditCapture = preauthAuditCapture{inner: &gatewayusage.AuditCaptureContext{}}
	service := gatewayproxyhealth.NewProxyHealthService(nil, nil, gatewayproxyhealth.ProxyHealthOptions{}, nil)
	loop.c.engine = &gatewaydispatch.Engine{ProxyHealth: chainProxyHealthPort{service: service}}

	accounts := []gatewaydispatch.AccountCandidate{
		{ID: "acc_1", Name: "账户A", VendorCode: "gpt", BaseURL: "https://upstream.example", SystemAccountID: "sys_1"},
		{ID: "acc_2", Name: "账户B", VendorCode: "gpt", BaseURL: "https://upstream.example", SystemAccountID: "sys_1"},
	}
	for _, candidate := range accounts {
		request := bodyAttachedRequest(t, http.MethodPost, "/v1/chat/completions",
			`{"model":"gpt-test","messages":[]}`)
		recorder := httptest.NewRecorder()
		res := gatewaypreauth.NewTrackingWriter(recorder)
		dispatched := gatewaydispatch.UpstreamDispatchResult{
			Account:          candidate,
			UpstreamURL:      "https://upstream.example/v1/chat/completions",
			AttemptStartedAt: time.Now().UnixMilli(),
			Response: gatewaydispatch.NewGatewayUpstreamResponseForTransform(http.StatusOK,
				http.Header{"Content-Type": []string{"application/json"}},
				&nonStreamFailureBody{err: errors.New("connection reset")}),
		}
		loop.c.handleUpstreamResponse(request, res, loop.auditCapture, loop.current, dispatched,
			loop.startedAt, gatewayruntimecache.GatewaySettings{}, requestBudgets{}, nil)
		if recorder.Code != http.StatusServiceUnavailable {
			t.Fatalf("%s 应返回固定 503: %d", candidate.ID, recorder.Code)
		}
	}
	order, err := loop.c.engine.ProxyHealth.OrderAsync(context.Background(), accounts, nil)
	if err != nil {
		t.Fatalf("OrderAsync = %v", err)
	}
	if !order.BypassedAllAvoided || order.Applied {
		t.Fatalf("同桶两个账号在窗口内失败后应全部避让并旁路: %+v", order)
	}
}

func TestNonStreamCompleteNon2xxAndProtocolFailureDoNotRecord(t *testing.T) {
	t.Run("complete_non_2xx", func(t *testing.T) {
		h := newNonStreamFailureHarness(t)
		request := bodyAttachedRequest(t, http.MethodPost, "/v1/chat/completions",
			`{"model":"gpt-test","messages":[]}`)
		recorder := httptest.NewRecorder()
		res := gatewaypreauth.NewTrackingWriter(recorder)
		candidate := gatewaydispatch.AccountCandidate{
			ID: "acc_2xx", Name: "账户2xx", VendorCode: "gpt", BaseURL: "https://upstream.example", SystemAccountID: "sys_1",
		}
		dispatched := gatewaydispatch.UpstreamDispatchResult{
			Account:          candidate,
			UpstreamURL:      "https://upstream.example/v1/chat/completions",
			AttemptStartedAt: time.Now().UnixMilli(),
			Response: gatewaydispatch.NewGatewayUpstreamResponseForTransform(http.StatusBadGateway,
				http.Header{"Content-Type": []string{"application/json"}},
				io.NopCloser(strings.NewReader(`{"error":{"message":"upstream failed","type":"server_error"}}`))),
		}
		h.loop.c.handleUpstreamResponse(request, res, h.loop.auditCapture, h.loop.current, dispatched,
			h.loop.startedAt, gatewayruntimecache.GatewaySettings{}, requestBudgets{}, nil)
		if len(h.tracker.PendingFailures) != 0 {
			t.Fatalf("完整非 2xx 不得写来源待确认失败: %+v", h.tracker.PendingFailures)
		}
		if len(h.health.upstreamFailures) != 0 {
			t.Fatalf("完整非 2xx 不得写共享上游桶: %v", h.health.upstreamFailures)
		}
	})

	t.Run("empty_protocol_failure", func(t *testing.T) {
		h := newNonStreamFailureHarness(t)
		request := bodyAttachedRequest(t, http.MethodPost, "/v1/chat/completions",
			`{"model":"gpt-test","messages":[]}`)
		recorder := httptest.NewRecorder()
		res := gatewaypreauth.NewTrackingWriter(recorder)
		candidate := gatewaydispatch.AccountCandidate{
			ID: "acc_204", Name: "账户204", VendorCode: "gpt", BaseURL: "https://upstream.example", SystemAccountID: "sys_1",
		}
		dispatched := gatewaydispatch.UpstreamDispatchResult{
			Account:          candidate,
			UpstreamURL:      "https://upstream.example/v1/chat/completions",
			AttemptStartedAt: time.Now().UnixMilli(),
			Response: gatewaydispatch.NewGatewayUpstreamResponseForTransform(http.StatusNoContent,
				http.Header{}, nil),
		}
		h.loop.c.handleUpstreamResponse(request, res, h.loop.auditCapture, h.loop.current, dispatched,
			h.loop.startedAt, gatewayruntimecache.GatewaySettings{}, requestBudgets{}, nil)
		if len(h.tracker.PendingFailures) != 0 {
			t.Fatalf("协议失败不得写来源待确认失败: %+v", h.tracker.PendingFailures)
		}
		if len(h.health.upstreamFailures) != 0 {
			t.Fatalf("协议失败不得写共享上游桶: %v", h.health.upstreamFailures)
		}
	})

	t.Run("diagnostic_traffic", func(t *testing.T) {
		h := newNonStreamFailureHarness(t)
		h.loop.current.UsageContext.TrafficSource = "manual_account_test"
		code, _, _ := h.call(t, "acc_diag",
			&nonStreamFailureBody{err: errors.New("connection reset")}, "application/json")
		if code != http.StatusServiceUnavailable {
			t.Fatalf("诊断流量应保持既有 503: %d", code)
		}
		if len(h.tracker.PendingFailures) != 0 || len(h.health.upstreamFailures) != 0 {
			t.Fatalf("诊断流量不得记账: pending=%+v bucket=%v", h.tracker.PendingFailures, h.health.upstreamFailures)
		}
	})

	t.Run("client_cancelled", func(t *testing.T) {
		h := newNonStreamFailureHarness(t)
		request := bodyAttachedRequest(t, http.MethodPost, "/v1/chat/completions",
			`{"model":"gpt-test","messages":[]}`)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		request.HTTP = request.HTTP.WithContext(ctx)
		recorder := httptest.NewRecorder()
		res := gatewaypreauth.NewTrackingWriter(recorder)
		candidate := gatewaydispatch.AccountCandidate{
			ID: "acc_cancel", Name: "账户取消", VendorCode: "gpt", BaseURL: "https://upstream.example", SystemAccountID: "sys_1",
		}
		dispatched := gatewaydispatch.UpstreamDispatchResult{
			Account:          candidate,
			UpstreamURL:      "https://upstream.example/v1/chat/completions",
			AttemptStartedAt: time.Now().UnixMilli(),
			Response: gatewaydispatch.NewGatewayUpstreamResponseForTransform(http.StatusOK,
				http.Header{"Content-Type": []string{"application/json"}},
				&nonStreamFailureBody{err: errors.New("connection reset")}),
		}
		h.loop.c.handleUpstreamResponse(request, res, h.loop.auditCapture, h.loop.current, dispatched,
			h.loop.startedAt, gatewayruntimecache.GatewaySettings{}, requestBudgets{}, nil)
		if len(h.tracker.PendingFailures) != 0 || len(h.health.upstreamFailures) != 0 {
			t.Fatalf("客户端取消不得记账: pending=%+v bucket=%v", h.tracker.PendingFailures, h.health.upstreamFailures)
		}
	})
}
