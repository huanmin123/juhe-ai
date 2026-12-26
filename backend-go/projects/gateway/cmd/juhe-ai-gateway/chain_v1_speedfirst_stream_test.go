package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayrouting"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayruntimecache"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayusage"
)

// 在真实决策闭包已预留、尚未返回时控制读取顺序。尝试已有近 10s
// 耗时，若 200 之后重启完整截止，测试会先命中等待上限。
func TestSpeedFirstStreamBodyHandoff(t *testing.T) {
	for _, tc := range []string{"deadline", "read", "cancel", "failure", "not_degraded", "no_target", "no_window", "committed", "search"} {
		t.Run(tc, func(t *testing.T) {
			fake := &speedFirstTotalTimeFake{degraded: map[string]bool{"acc_1": tc != "not_degraded", "acc_2": tc == "no_target"}}
			loop := totalDeadlineLoop(t, fake)
			store := &t388ReservationStore{}
			loop.c.engine.Concurrency = store
			loop.auditCapture = preauthAuditCapture{inner: &gatewayusage.AuditCaptureContext{}}
			if tc == "no_window" {
				loop.current.ActiveGatewaySettings.GatewayAttemptStartMinWindowMs = 30_000
				loop.budgets.wall, _ = gatewayrouting.NewGatewayRequestWallBudget(gatewayrouting.GatewayRequestWallBudgetOptions{
					RequestAcceptedAtMs: 1_000, BudgetMs: int64PtrOf(30_000 + gatewayrouting.DefaultGatewayFinalResponseReserveMs),
					Now: func() int64 { return 1_000 },
				}, nil)
			}
			loop.beginSpeedFirstCycle()
			defer loop.releasePendingSpeedFirstReservation()
			req := bodyAttachedRequest(t, http.MethodPost, "/v1/chat/completions", `{"model":"gpt-test","stream":true,"messages":[]}`)
			ctx, cancel := context.WithCancel(req.HTTP.Context())
			defer cancel()
			req.HTTP = req.HTTP.WithContext(ctx)
			commit := &gatewayresponse.DownstreamCommitState{}
			if tc == "committed" {
				commit.MarkSemanticCommitted(5)
			}
			if tc == "search" {
				req.HTTP.Header.Set("x-juhe-ai-purpose", "chat_web_search")
			}
			reader, writer := io.Pipe()
			defer writer.Close()
			coordinator := gatewaydispatch.NewNormalRouteFirstByteAttemptCoordinator()
			deadline := t301FirstByteDeadline()
			deadline.EffectiveDeadlineMs, deadline.ConfiguredDeadlineMs = 10_000, 10_000
			closure := loop.onNormalRouteFirstByteDeadline(ctx, loop.current)
			ready := make(chan gatewaydispatch.FirstByteDeadlineAction, 1)
			release, returned := make(chan struct{}), make(chan struct{})
			var once sync.Once
			resume := func() { once.Do(func() { close(release) }) }
			defer resume()
			now := time.Now().UnixMilli()
			d := gatewaydispatch.UpstreamDispatchResult{
				Account: loop.current.Accounts[0], AttemptStartedAt: now - 9_900,
				Response: gatewaydispatch.NewGatewayUpstreamResponseForTransform(http.StatusOK,
					http.Header{"Content-Type": []string{"text/event-stream"}}, reader),
				TimeoutProfile:                gatewayrouting.GatewayTimeoutProfile{FirstResponseTimeoutMs: 60_000, IdleTimeoutMs: 30_000, UncommittedAttemptMaxLifetimeMs: 120_000},
				ResponsePrecommitDeadlineAtMs: int64PtrOf(now + 30_000),
				NormalRouteFirstByteDeadline:  &deadline, FirstByteDeadlineCoordinator: coordinator,
				OnFirstByteDeadline: func(in gatewaydispatch.FirstByteDeadlineDecisionInput) gatewaydispatch.FirstByteDeadlineAction {
					defer close(returned)
					action := closure(in, loop.current.Accounts[0], deadline, coordinator)
					ready <- action
					<-release
					return action
				},
			}
			excluded := tc == "committed" || tc == "search"
			if excluded {
				d.AttemptStartedAt = now - 11_000
			}
			recorder := httptest.NewRecorder()
			res := gatewaypreauth.NewTrackingWriter(recorder)
			result := make(chan gatewayresponse.UpstreamResponseHandlingResult, 1)
			go func() {
				result <- loop.c.handleUpstreamResponse(req, res, loop.auditCapture, loop.current, d,
					now-20_000, gatewayruntimecache.GatewaySettings{}, requestBudgets{}, commit)
			}()
			if _, err := io.WriteString(writer, ": ping\n\ndata: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\"}}]}\n\n"); err != nil {
				t.Fatal(err)
			}
			shouldReserve := !excluded && tc != "not_degraded" && tc != "no_target" && tc != "no_window"
			if !excluded {
				action := t388Await(t, ready, "首字截止")
				if (action == gatewaydispatch.FirstByteDeadlineActionAbort) != shouldReserve {
					t.Fatalf("decision = %q, expected reservation %v", action, shouldReserve)
				}
			}
			switch tc {
			case "deadline":
				// 决策已到点，后续占位或半截事件也不能撤销它。
				if _, err := io.WriteString(writer, "data: {\"choices\":["); err != nil {
					t.Fatal(err)
				}
				resume()
			case "cancel":
				cancel()
			case "failure":
				writer.CloseWithError(errors.New("upstream read failed"))
			default:
				if !shouldReserve {
					resume()
				}
				if _, err := io.WriteString(writer, slowCompactionSSEPayload()); err != nil {
					t.Fatal(err)
				}
				writer.Close()
			}
			got := t388Await(t, result, "流式裁决")
			if got.FirstByteDeadlineCutover != (tc == "deadline") {
				t.Fatalf("unexpected cutover: %+v", got)
			}
			if tc == "deadline" {
				if res.HeadersSent() || recorder.Body.Len() != 0 || got.RetryUpstream || got.AlreadyFinalized || store.released.Load() != 0 {
					t.Fatalf("cutover wrote or released early: %+v", got)
				}
				if loop.settleFirstByteDeadlineCutoverVerdict(ctx, d, got) || loop.speedFirstCutoverReservation == nil ||
					loop.speedFirstCutoverReservation.TargetAccountID() != "acc_2" || len(loop.speedFirstRetryCandidateAccountIds) != 1 {
					t.Fatal("reserved target not carried into next dispatch")
				}
			} else if tc != "cancel" && tc != "failure" && !strings.Contains(recorder.Body.String(), "压缩慢首段内容") {
				t.Fatalf("body = %q, handling = %+v", recorder.Body.String(), got)
			}
			if shouldReserve && tc != "deadline" && store.refunded.Load() != 1 {
				t.Fatal("read/cancellation must release before late callback returns")
			}
			resume()
			if !excluded {
				t388Await(t, returned, "决策返回")
			}
			loop.releasePendingSpeedFirstReservation()
			want := int32(0)
			if shouldReserve {
				want = 1
			}
			if store.acquired.Load() != want || store.released.Load() != want || store.refunded.Load() != want {
				t.Fatalf("acquired/released/refunded = %d/%d/%d", store.acquired.Load(), store.released.Load(), store.refunded.Load())
			}
			defer fake.lock()()
			if (!excluded && fake.firstSlowCalls != 1) || (excluded && fake.firstSlowCalls != 0) {
				t.Fatalf("first byte samples = %d", fake.firstSlowCalls)
			}
		})
	}
}
