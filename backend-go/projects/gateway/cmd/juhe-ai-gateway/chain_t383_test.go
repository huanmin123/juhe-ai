package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayclientip"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-platform/pgtestkit"
)

func TestT383FallbackRouteActionSettlement(t *testing.T) {
	cases := []struct {
		name, outcome          string
		failure                *gatewayrouting.GatewayRouteFinalFailure
		cancel, ended, confirm bool
	}{
		{name: "capacity_429", outcome: "temporarily_blocked", failure: &gatewayrouting.GatewayRouteFinalFailure{StatusCode: http.StatusTooManyRequests, ErrorCode: "rate_limit_exceeded", ErrorType: "rate_limit_exceeded"}, confirm: true},
		{name: "hard_exhausted", outcome: "hard_exhausted", confirm: true},
		{name: "cancelled", failure: &gatewayrouting.GatewayRouteFinalFailure{StatusCode: http.StatusTooManyRequests}, cancel: true},
		{name: "downstream_ended", failure: &gatewayrouting.GatewayRouteFinalFailure{StatusCode: http.StatusTooManyRequests}, ended: true},
		{name: "temporarily_blocked", outcome: "temporarily_blocked"},
		{name: "client_handoff", outcome: gatewaypreauth.RouteOutcomeClientHandoff},
		{name: "retry_handoff", failure: &gatewayrouting.GatewayRouteFinalFailure{StatusCode: http.StatusServiceUnavailable, ErrorCode: gatewaypreauth.GatewayStreamClientRetryErrorCode}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			sink := &recordingFailureSink{}
			loop, avoidance, tracker := newAvoidanceTestLoop(t, sink, &recordingMetadataCapture{})
			loop.c.preauth.Responses = gatewayresponse.NewSink(gatewayresponse.SinkDeps{})
			rememberAvoidanceFailure(avoidance, tracker, "acc_a")
			loop.actionVisitedGroups["group_b"] = true
			if tc.ended {
				loop.res.End()
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			action := &gatewaypreauth.RouteAction{UsageContext: gatewaypreauth.GatewayFailureUsageContext{GroupID: "group_b"}, Coordination: gatewaypreauth.RouteActionCoordination{Outcome: tc.outcome}, Failure: tc.failure}
			next, err := loop.resolveRouteAction(ctx, gatewaypreauth.PreflightResult{RouteAction: action})
			if err != nil || next != nil {
				t.Fatalf("next=%v err=%v", next, err)
			}
			row, exists := avoidanceRow(avoidance, "acc_a")
			if tc.confirm {
				if !exists || row.FailureCount != 1 || len(tracker.PendingFailures) != 0 {
					t.Fatalf("want one confirmation: row=%+v exists=%v pending=%+v", row, exists, tracker.PendingFailures)
				}
			} else if exists {
				t.Fatalf("must not confirm: row=%+v", row)
			} else if (tc.cancel || tc.ended) && len(tracker.PendingFailures) != 0 {
				t.Fatalf("客户端中止未丢弃 pending: %+v", tracker.PendingFailures)
			}
		})
	}
}

func TestT383PreflightDirectExit(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		status                          int
		cancel, ended, confirm, discard bool
	}{
		{name: "written_429", status: 429, confirm: true},
		{name: "empty_without_response"},
		{name: "cancelled_after_write", status: 429, cancel: true, discard: true},
		{name: "already_ended", status: 429, ended: true, discard: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			loop, avoidance, tracker := newAvoidanceTestLoop(t, &recordingFailureSink{}, &recordingMetadataCapture{})
			rememberAvoidanceFailure(avoidance, tracker, "acc_a")
			if tc.status != 0 {
				loop.res.WriteHeader(tc.status)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if tc.cancel {
				cancel()
			}
			loop.settleFallbackPreflightExit(ctx, tc.ended)
			row, exists := avoidanceRow(avoidance, "acc_a")
			if tc.confirm {
				if !exists || row.FailureCount != 1 || len(tracker.PendingFailures) != 0 {
					t.Fatalf("row=%+v exists=%v pending=%+v", row, exists, tracker.PendingFailures)
				}
				loop.settleFallbackPreflightExit(ctx, false)
				row, _ = avoidanceRow(avoidance, "acc_a")
				if row.FailureCount != 1 {
					t.Fatalf("重复结算: %+v", row)
				}
			} else {
				if exists {
					t.Fatalf("误确认: %+v", row)
				}
				if tc.discard && len(tracker.PendingFailures) != 0 {
					t.Fatalf("未丢弃: %+v", tracker.PendingFailures)
				}
			}
		})
	}
}

func TestT383LockAndFamilyHandoffDoNotConfirm(t *testing.T) {
	for _, family := range []bool{false, true} {
		t.Run(map[bool]string{false: "account", true: "family"}[family], func(t *testing.T) {
			loop, avoidance, tracker := newAvoidanceTestLoop(t, &recordingFailureSink{}, &recordingMetadataCapture{})
			rememberAvoidanceFailure(avoidance, tracker, "acc_a")
			var err error = &gatewaydispatch.AccountLockHoldError{AccountID: "acc_a"}
			if family {
				err = &gatewaydispatch.FamilyLockHoldError{AccountID: "acc_a", FamilyID: "family_a"}
			}
			if !loop.settleDispatchError(context.Background(), err) {
				t.Fatal("hold 未结束")
			}
			if row, exists := avoidanceRow(avoidance, "acc_a"); exists {
				t.Fatalf("hold 误确认: %+v", row)
			}
		})
	}
}

func TestT383PreflightFailureAfterSSEHeartbeat(t *testing.T) {
	for _, protocol := range []gatewaypreauth.GatewayErrorProtocol{gatewaypreauth.GatewayErrorProtocolAnthropic, gatewaypreauth.GatewayErrorProtocolGemini} {
		t.Run(string(protocol), func(t *testing.T) {
			loop, avoidance, tracker := newAvoidanceTestLoop(t, &recordingFailureSink{}, &recordingMetadataCapture{})
			rememberAvoidanceFailure(avoidance, tracker, "acc_a")
			w := httptest.NewRecorder()
			loop.res = gatewaypreauth.NewTrackingWriter(w)
			loop.res.Header().Set("Content-Type", "text/event-stream")
			_, _ = loop.res.Write([]byte(": heartbeat\n\n"))
			loop.settleFallbackPreflightExit(context.Background(), false)
			if len(tracker.PendingFailures) != 1 {
				t.Fatal("心跳不应结算")
			}
			gatewaypreauth.SendGatewayErrorResponse(loop.res, 429, gatewaypreauth.GatewayErrorPayloadOf("busy", "rate_limit_exceeded", "rate_limit_exceeded"), gatewaypreauth.SendGatewayErrorResponseOptions{Protocol: protocol})
			loop.settleFallbackPreflightExit(context.Background(), false)
			row, exists := avoidanceRow(avoidance, "acc_a")
			if loop.res.StatusCode() != 200 || !loop.res.WritableEnded() || !strings.Contains(w.Body.String(), "error") || !exists || row.FailureCount != 1 || len(tracker.PendingFailures) != 0 {
				t.Fatalf("流式失败结算 status=%d body=%q row=%+v exists=%v", loop.res.StatusCode(), w.Body.String(), row, exists)
			}
		})
	}
}

func TestT383RouteActionAfterHeartbeat(t *testing.T) {
	for _, tc := range []struct {
		path  string
		frame bool
	}{{"/v1/messages", true}, {"/v1/gemini", true}, {"/v1/chat/completions", false}} {
		t.Run(tc.path, func(t *testing.T) {
			loop, avoidance, tracker := newAvoidanceTestLoop(t, &recordingFailureSink{}, &recordingMetadataCapture{})
			loop.c.preauth.Responses = gatewayresponse.NewSink(gatewayresponse.SinkDeps{})
			loop.req = gatewaypreauth.NewGatewayRequest(httptest.NewRequest(http.MethodPost, tc.path, nil))
			rememberAvoidanceFailure(avoidance, tracker, "acc_a")
			loop.actionVisitedGroups["group_b"] = true
			w := httptest.NewRecorder()
			loop.res = gatewaypreauth.NewTrackingWriter(w)
			loop.res.Header().Set("Content-Type", "text/event-stream")
			_, _ = loop.res.Write([]byte(": heartbeat\n\n"))
			action := &gatewaypreauth.RouteAction{UsageContext: gatewaypreauth.GatewayFailureUsageContext{GroupID: "group_b"}, Failure: &gatewayrouting.GatewayRouteFinalFailure{StatusCode: 429, ErrorCode: "rate_limit_exceeded", Message: "busy"}}
			next, err := loop.resolveRouteAction(context.Background(), gatewaypreauth.PreflightResult{RouteAction: action})
			row, exists := avoidanceRow(avoidance, "acc_a")
			if err != nil || next != nil || w.Code != 200 || strings.Contains(w.Body.String(), "error") != tc.frame || exists != tc.frame || (exists && row.FailureCount != 1) {
				t.Fatalf("err=%v next=%v body=%q row=%+v exists=%v", err, next, w.Body.String(), row, exists)
			}
		})
	}
}

type t383Audit struct {
	recordingMetadataCapture
	outcomes []string
}

func (c *t383Audit) Finalize(input gatewaypreauth.AuditFinalizeInput) {
	c.outcomes = append(c.outcomes, input.Outcome)
}

type t383CancelCandidate struct {
	err error
	w1vCandidatePipelineStub
	cancel context.CancelFunc
}

func (c *t383CancelCandidate) ResolveNextGroupFallbackCandidate(context.Context, gatewaypreauth.GroupFallbackCandidateInput) (gatewaypreauth.GroupFallbackCandidate, bool, error) {
	c.cancel()
	return gatewaypreauth.GroupFallbackCandidate{}, false, c.err
}

func TestT383FallbackCandidateCancellationDiscardsPending(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
	}{{"error", context.Canceled}, {"no_candidate", nil}} {
		t.Run(tc.name, func(t *testing.T) {
			loop, avoidance, tracker := newAvoidanceTestLoop(t, &recordingFailureSink{}, &recordingMetadataCapture{})
			rememberAvoidanceFailure(avoidance, tracker, "acc_a")
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			audit := &t383Audit{}
			loop.auditCapture = audit
			loop.c.preauth.Candidates = &t383CancelCandidate{cancel: cancel, err: tc.err}
			loop.current.RoutePlanSnapshot = gatewayrouting.RoutePlanSnapshot[string]{OrderedAllowedTargets: []string{"group_main", "group_b"}, Cursor: 0}
			loop.current.APIKeyRecord = &gatewayruntimecache.GatewayAPIKeyRow{GroupBindings: []gatewayruntimecache.GatewayAPIKeyGroupBindingRow{{GroupID: "group_main"}, {GroupID: "group_b"}}}
			result, err := loop.switchToFallbackGroup(ctx, "upstream_accounts_exhausted")
			if err != nil || result != v1FallbackCompleted {
				t.Fatalf("cancelled fallback result=%q err=%v", result, err)
			}
			if len(tracker.PendingFailures) != 0 {
				t.Fatalf("取消须丢弃: %+v", tracker.PendingFailures)
			}
			if row, exists := avoidanceRow(avoidance, "acc_a"); exists {
				t.Fatalf("取消误确认: %+v", row)
			}
			if len(audit.outcomes) != 1 || audit.outcomes[0] != "downstream_closed" || loop.res.HeadersSent() {
				t.Fatalf("取消出口审计或响应错误 outcomes=%v headers=%v", audit.outcomes, loop.res.HeadersSent())
			}
		})
	}
}

func TestT383CancelledFallbackReleasesUnclaimedSlot(t *testing.T) {
	loop, avoidance, tracker := newAvoidanceTestLoop(t, &recordingFailureSink{}, &recordingMetadataCapture{})
	rememberAvoidanceFailure(avoidance, tracker, "acc_a")
	ctx, cancel := context.WithCancel(context.Background())
	releases := 0
	next := &gatewaypreauth.DispatchContext{ReleaseClientIPConcurrency: func() { releases++ }}
	if loop.stopCancelledFallback(ctx, next) || releases != 0 {
		t.Fatal("正常切换提前释放")
	}
	cancel()
	if !loop.stopCancelledFallback(ctx, next) || releases != 1 || len(tracker.PendingFailures) != 0 {
		t.Fatalf("释放次数=%d pending=%d", releases, len(tracker.PendingFailures))
	}
}

// TestT383FallbackTransportIntegration 使用隔离 PG 夹具和本地 HTTP 上游，
// 覆盖真实派发、回退预检、IP 并发闸口及来源失败结算的完整调用链。
func TestT383FallbackTransportIntegration(t *testing.T) {
	pgtestkit.SkipUnlessExternalAuthorized(t)
	for _, tc := range []struct {
		name          string
		blockFallback bool
		short502      bool
	}{
		{name: "fallback_capacity_429", blockFallback: true},
		{name: "fallback_success", blockFallback: false},
		{name: "incomplete_502_fallback", short502: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fixture := newChainFixture(t)
			shortenChainWaitBudgets(t, fixture)
			var firstHits, secondHits atomic.Int64
			first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				firstHits.Add(1)
				if tc.short502 {
					w.Header().Set("Content-Length", "100")
					w.WriteHeader(http.StatusBadGateway)
					_, _ = w.Write([]byte("bad"))
					return
				}
				conn, _, err := w.(http.Hijacker).Hijack()
				if err != nil {
					t.Errorf("hijack upstream: %v", err)
					return
				}
				_ = conn.Close() // 读取响应头前 EOF，是可安全切换的传输失败。
			}))
			defer first.Close()
			second := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				secondHits.Add(1)
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(`{"id":"chatcmpl-t383","object":"chat.completion","model":"gpt-test","choices":[{"index":0,"message":{"role":"assistant","content":"t383-fallback-ok"},"finish_reason":"stop"}]}`))
			}))
			defer second.Close()
			chainPointAccountAtUpstream(t, fixture.db, fixture.accountID, first.URL)
			w1vSeedPlainGroup(t, fixture, "group_fb", second.URL)
			if _, err := fixture.db.Exec(fixtureBind(`INSERT INTO route_strategy_groups (id, route_strategy_id, system_account_id, group_id, priority, weight, status, created_at) VALUES ('rsg_t383', 'rs_1', ?, 'group_fb', 1, 1, 'active', ?)`), fixture.systemAccount, "2026-09-04T00:00:00.000Z"); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.db.Exec(`UPDATE api_keys SET client_ip_concurrency_limit = 1 WHERE id = 'key_1'`); err != nil {
				t.Fatal(err)
			}
			slots, err := gatewayclientip.NewClientIPConcurrency(gatewayclientip.ClientIPConcurrencyOptions{})
			if err != nil {
				t.Fatal(err)
			}
			defer slots.Close()
			if tc.blockFallback {
				held, err := slots.AcquireClientIPSlot(context.Background(), gatewayclientip.ClientIPConcurrencyAcquireInput{SystemAccountID: fixture.systemAccount, GroupID: "group_fb", APIKeyID: "key_1", ClientIP: "127.0.0.1", Limit: 1})
				if err != nil || !held.Acquired || !held.Enabled {
					t.Fatalf("占用 B 并发槽: decision=%+v err=%v", held, err)
				}
				defer held.Release()
			}
			deps := chainSmokeDeps(t, fixture, gatewaypreauth.SystemClock{}, filepath.Join(t.TempDir(), "spool"))
			deps.ClientIPSlots = newChainClientIPConcurrency(slots)
			avoidance, ok := deps.Avoidance.(*gatewayclientip.Avoidance)
			if !ok {
				t.Fatalf("回避服务类型 %T", deps.Avoidance)
			}
			chain, shutdown, err := composeGatewayChain(deps)
			if err != nil {
				t.Fatalf("compose gateway: %v", err)
			}
			defer shutdown()
			server := httptest.NewServer(chain)
			defer server.Close()
			status, body := chainV1ChatRequest(t, server.URL, fixture.apiKeySecret, `{"model":"gpt-test","messages":[{"role":"user","content":"t383"}]}`)
			if tc.blockFallback {
				if status != http.StatusTooManyRequests {
					t.Fatalf("status=%d want=429 body=%s", status, body)
				}
				if secondHits.Load() != 0 {
					t.Fatalf("B 本地并发拒绝仍出站 %d 次", secondHits.Load())
				}
			} else {
				if status != http.StatusOK || !strings.Contains(body, "t383-fallback-ok") {
					t.Fatalf("status=%d body=%s", status, body)
				}
				if secondHits.Load() != 1 {
					t.Fatalf("B 实际出站次数=%d", secondHits.Load())
				}
			}
			if firstHits.Load() == 0 {
				t.Fatal("A 未真实出站")
			}
			row, exists := avoidanceRow(avoidance, fixture.accountID)
			if !exists || row.FailureCount != 1 || row.APIKeyID != "key_1" || row.ClientIP != "127.0.0.1" {
				t.Fatalf("A 来源结算: row=%+v exists=%v", row, exists)
			}
			if row, exists := avoidanceRow(avoidance, "acc_group_fb"); exists {
				t.Fatalf("B 不应记录来源失败: %+v", row)
			}
		})
	}
}
