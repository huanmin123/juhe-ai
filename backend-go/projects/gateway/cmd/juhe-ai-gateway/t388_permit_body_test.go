package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayaccounteffects"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
)

type t388BodyLostStore struct {
	*gatewayaccounteffects.InMemoryKeyModelRuntimeStore
	renewals atomic.Int64
}

func (s *t388BodyLostStore) RenewForeground(context.Context, gatewayaccounteffects.KeyModelForegroundPermit) (*gatewayaccounteffects.KeyModelForegroundPermit, error) {
	s.renewals.Add(1)
	return nil, errors.New("injected renewal failure")
}

// 模拟已收到 200 响应头，但正文尚无有效输出时的许可续租失败。
func TestT388PermitBodyLoss(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			var calls atomic.Int64
			release := make(chan struct{})
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				calls.Add(1)
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
				select {
				case <-r.Context().Done():
				case <-release:
				}
			}))
			defer server.Close()
			defer close(release)

			store := &t388BodyLostStore{InMemoryKeyModelRuntimeStore: gatewayaccounteffects.NewInMemoryKeyModelRuntimeStore(nil)}
			scheduler := gatewayaccounteffects.NewManualScheduler()
			prepared, err := gatewayaccounteffects.PrepareGatewayKeyModelAttempt(context.Background(), store, gatewayaccounteffects.PrepareGatewayKeyModelAttemptInput{
				Route: gatewayaccounteffects.GatewayKeyModelCapability{AccountID: "acc_1", Capability: gatewayaccounteffects.CapabilityKey{
					CredentialSourceAccountID: "acc_1", ClientModel: "gpt-test", ClientEndpointFamily: "openai_chat_completions",
					FinalUpstreamModel: "gpt-test", UpstreamEndpointMode: "chat_completions", DispatchRevision: 1,
				}}, RequestID: "request-1", AttemptID: "attempt-1", Scheduler: scheduler,
			})
			if err != nil || prepared.Status != gatewayaccounteffects.AttemptPreparationAdmitted || prepared.Attempt == nil {
				t.Fatalf("许可准入失败: %+v err=%v", prepared, err)
			}
			parent, cancel := context.WithCancel(context.Background())
			defer cancel()
			signal := gatewaydispatch.MergePermitLostSignal(parent, prepared.Attempt.PermitLost())
			upstream, err := gatewaydispatch.RequestUpstream(context.Background(), server.URL, gatewaydispatch.UpstreamRequestOptions{Method: http.MethodPost, Signal: signal}, gatewaydispatch.TransportDeps{})
			if err != nil {
				t.Fatalf("获取上游响应头: %v", err)
			}
			defer upstream.Body.Close()
			if upstream.Status() != http.StatusOK {
				t.Fatalf("上游状态 = %d", upstream.Status())
			}
			if n := scheduler.Fire(); n != 1 {
				t.Fatalf("续租回调数 = %d", n)
			}
			select {
			case <-signal.Done():
			case <-time.After(3 * time.Second):
				t.Fatal("许可失效未取消上游信号")
			}
			if parent.Err() != nil || store.renewals.Load() != 1 || calls.Load() != 1 {
				t.Fatalf("失效前提不符: parent=%v renewals=%d requests=%d", parent.Err(), store.renewals.Load(), calls.Load())
			}

			h := newNonStreamFailureHarness(t)
			request := bodyAttachedRequest(t, http.MethodPost, "/v1/chat/completions", fmt.Sprintf(`{"model":"gpt-test","messages":[],"stream":%t}`, stream))
			recorder := httptest.NewRecorder()
			res := gatewaypreauth.NewTrackingWriter(recorder)
			dispatched := gatewaydispatch.UpstreamDispatchResult{
				Account:  gatewaydispatch.AccountCandidate{ID: "acc_1", Name: "账户", VendorCode: "gpt", BaseURL: server.URL, SystemAccountID: "sys_1"},
				Response: upstream, UpstreamURL: server.URL, AttemptStartedAt: time.Now().UnixMilli(), KeyModelAttempt: prepared.Attempt,
			}
			handling := h.loop.c.handleUpstreamResponse(request, res, h.loop.auditCapture, h.loop.current, dispatched, h.loop.startedAt, gatewayruntimecache.GatewaySettings{}, requestBudgets{}, nil)
			if !handling.GatewayLocalFailure || handling.ErrorCode != gatewaydispatch.KeyModelPermitLostCode || handling.RetryUpstream || handling.TransportFailure != nil {
				t.Errorf("许可失效必须归因网关本地且禁止重放/传输失败: %+v", handling)
			}
			if len(h.tracker.PendingFailures) != 0 || len(h.health.upstreamFailures) != 0 {
				t.Errorf("许可失效不得归因上游: pending=%+v bucket=%v", h.tracker.PendingFailures, h.health.upstreamFailures)
			}
			if recorder.Body.Len() != 0 {
				t.Errorf("许可失效交由 loop 处理，不得写伪 503: code=%d body=%q", recorder.Code, recorder.Body.String())
			}
		})
	}
}

// 对照：没有失租时真实 HTTP 正文截断仍按上游传输失败处理。
func TestT388PermitBodyRealDisconnect(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if stream {
					w.Header().Set("Content-Type", "text/event-stream")
				} else {
					w.Header().Set("Content-Type", "application/json")
				}
				w.Header().Set("Content-Length", "100")
				w.WriteHeader(http.StatusOK)
				w.(http.Flusher).Flush()
			}))
			defer server.Close()
			upstream, err := gatewaydispatch.RequestUpstream(context.Background(), server.URL, gatewaydispatch.UpstreamRequestOptions{Method: http.MethodPost}, gatewaydispatch.TransportDeps{})
			if err != nil {
				t.Fatalf("获取上游响应头: %v", err)
			}
			defer upstream.Body.Close()
			h := newNonStreamFailureHarness(t)
			request := bodyAttachedRequest(t, http.MethodPost, "/v1/chat/completions", fmt.Sprintf(`{"model":"gpt-test","messages":[],"stream":%t}`, stream))
			recorder := httptest.NewRecorder()
			dispatched := gatewaydispatch.UpstreamDispatchResult{
				Account:  gatewaydispatch.AccountCandidate{ID: "acc_1", Name: "账户", VendorCode: "gpt", BaseURL: server.URL, SystemAccountID: "sys_1"},
				Response: upstream, UpstreamURL: server.URL, AttemptStartedAt: time.Now().UnixMilli(),
			}
			handling := h.loop.c.handleUpstreamResponse(request, gatewaypreauth.NewTrackingWriter(recorder), h.loop.auditCapture, h.loop.current, dispatched, h.loop.startedAt, gatewayruntimecache.GatewaySettings{}, requestBudgets{}, nil)
			if handling.ErrorCode == gatewaydispatch.KeyModelPermitLostCode {
				t.Errorf("真实断流不得归因为许可失效: %+v", handling)
			}
			if stream {
				if !handling.RetryUpstream || handling.TransportFailure == nil {
					t.Errorf("流式断流应保留上游传输失败重试: %+v", handling)
				}
			} else if recorder.Code != http.StatusServiceUnavailable || len(h.tracker.PendingFailures) != 1 || len(h.health.upstreamFailures) != 1 {
				t.Errorf("非流式断流应保留上游传输失败归因: code=%d pending=%+v bucket=%v", recorder.Code, h.tracker.PendingFailures, h.health.upstreamFailures)
			}
		})
	}
}
