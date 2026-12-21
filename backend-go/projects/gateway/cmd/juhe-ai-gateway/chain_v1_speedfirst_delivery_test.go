package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"testing/synctest"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaypreauth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayproxyhealth"
	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewayresponse"
)

func TestSpeedFirstSampleThresholdTie(t *testing.T) {
	for _, order := range []string{"截止先到", "完成先到", "截止写入中"} {
		t.Run(order, func(t *testing.T) {
			f := &speedFirstTotalTimeFake{}
			l := totalDeadlineLoop(t, f)
			generation := l.beginSpeedFirstCycle()
			l.speedFirstResponseEndedAtMs = 121000
			d := gatewaydispatch.UpstreamDispatchResult{Account: l.current.Accounts[0], AttemptStartedAt: 1000}
			ctx := context.Background()
			record := func() {
				scope, cfg := l.speedFirstLatencyScopeOf(l.current), l.current.NormalRouteSpeedFirstConfig
				if _, err := l.recordFirstByteSlowSample(ctx, f, scope, cfg, d.Account, generation, "首字截止"); err != nil {
					t.Fatal(err)
				}
				if _, err := l.recordTotalTimeSlowSample(ctx, f, scope, cfg, d.Account, generation, "总时间截止"); err != nil {
					t.Fatal(err)
				}
			}
			if order == "截止先到" {
				record()
			}
			if order == "截止写入中" {
				l.speedFirstByteSlowInFlight = true
				l.speedFirstTotalTimeSlowInFlight = true
				l.speedFirstTotalTimeSlowInFlightGeneration = generation
			}
			l.observeSpeedFirstResponseOutcome(ctx, l.current, d, gatewayresponse.UpstreamResponseHandlingResult{FirstTokenMs: int64PtrOf(8000)})
			if order == "完成先到" {
				record()
			}
			wantSlow, wantSuccess := 0, 0
			if order == "截止先到" {
				wantSlow = 1
			}
			if order == "完成先到" {
				wantSuccess = 1
			}
			if f.firstSlowCalls != wantSlow || f.totalSlowCalls != wantSlow || f.firstSuccessCalls != wantSuccess || f.totalSuccessCalls != wantSuccess {
				t.Fatalf("首字慢/恢复 %d/%d，总时间慢/恢复 %d/%d", f.firstSlowCalls, f.firstSuccessCalls, f.totalSlowCalls, f.totalSuccessCalls)
			}
		})
	}
}

func TestSpeedFirstSampleBudget(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		type key struct{}
		parent, stop := context.WithCancel(context.WithValue(context.Background(), key{}, "trace"))
		stop()
		start := time.Now()
		ctx, cancel := speedFirstSampleContext(parent)
		defer cancel()
		if ctx.Err() != nil || ctx.Value(key{}) != "trace" {
			t.Fatal("样本写入应保留请求值且独立于请求取消")
		}
		<-ctx.Done()
		if ctx.Err() != context.DeadlineExceeded || time.Since(start) != 3*time.Second {
			t.Fatalf("统计预算未按期截止，耗时 %s，错误 %v", time.Since(start), ctx.Err())
		}
	})
}

func TestSpeedFirstSampleTerminalBoundary(t *testing.T) {
	for _, tc := range []struct {
		name    string
		closed  bool
		elapsed int64
	}{
		{"下游中断不补记慢样本", true, 130000},
		{"下游中断不补记恢复", true, 500},
		{"结算跨过阈值不算慢", false, 119999},
		{"已超时按完成时刻补记", false, 130000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := &speedFirstTotalTimeFake{}
			l := totalDeadlineLoop(t, f)
			l.beginSpeedFirstCycle()
			d := gatewaydispatch.UpstreamDispatchResult{Account: l.current.Accounts[0], AttemptStartedAt: 1000, Response: gatewaydispatch.NewGatewayUpstreamResponseForTransform(200, nil, nil)}
			l.speedFirstResponseEndedAtMs = d.AttemptStartedAt + tc.elapsed
			h := gatewayresponse.UpstreamResponseHandlingResult{FirstTokenMs: &tc.elapsed}
			if tc.closed {
				h.ErrorCode = "downstream_connection_closed"
				h.GatewayLocalFailure = true
			}
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			l.observeSpeedFirstResponseOutcome(ctx, l.current, d, h)
			if tc.closed {
				if f.firstSlowCalls+f.firstSuccessCalls+f.totalSlowCalls+f.totalSuccessCalls != 0 {
					t.Fatal("下游断开后仍在补记")
				}
			} else if tc.elapsed > 120000 {
				if f.totalSlowCalls != 1 || f.totalSuccessCalls != 0 {
					t.Fatal("超时样本未正确记录")
				}
			} else if f.totalSlowCalls != 0 || len(f.totalSuccessArgs) != 1 || f.totalSuccessArgs[0][1] != tc.elapsed {
				t.Fatalf("总时间混入结算耗时 %v", f.totalSuccessArgs)
			}
		})
	}
}

type speedFirstPendingWrite struct {
	*speedFirstTotalTimeFake
	entered chan context.Context
	release chan struct{}
}

func (p *speedFirstPendingWrite) RecordFirstByteSlowAsync(ctx context.Context, a gatewaydispatch.AccountCandidate, s *gatewaydispatch.LatencyScopeInput, c *gatewaypreauth.NormalRouteSpeedFirstRuntimeConfig, reason string) (*gatewayproxyhealth.LatencySlowResult, error) {
	p.entered <- ctx
	<-p.release
	return p.speedFirstTotalTimeFake.RecordFirstByteSlowAsync(ctx, a, s, c, reason)
}

func TestSpeedFirstPendingWriteOnDisconnect(t *testing.T) {
	f := &speedFirstTotalTimeFake{}
	l := totalDeadlineLoop(t, f)
	p := &speedFirstPendingWrite{f, make(chan context.Context, 2), make(chan struct{})}
	l.c.engine.Latency = p
	l.beginSpeedFirstCycle()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := l.current.Accounts[0]
	call := l.onNormalRouteFirstByteDeadline(ctx, l.current)
	done := make(chan speedFirstDeadlineAction, 1)
	go func() {
		done <- call(gatewaydispatch.FirstByteDeadlineDecisionInput{}, a, t301FirstByteDeadline(), gatewaydispatch.NewNormalRouteFirstByteAttemptCoordinator())
	}()
	writeCtx := <-p.entered
	cancel()
	if writeCtx.Err() != nil {
		t.Error("已成立的慢样本被请求取消")
	}
	d := gatewaydispatch.UpstreamDispatchResult{Account: a, Response: gatewaydispatch.NewGatewayUpstreamResponseForTransform(200, nil, nil)}
	observed := make(chan struct{})
	go func() {
		l.observeSpeedFirstResponseOutcome(ctx, l.current, d, gatewayresponse.UpstreamResponseHandlingResult{FirstTokenMs: int64PtrOf(45000)})
		close(observed)
	}()
	select {
	case <-observed:
	case <-p.entered:
		t.Error("完成补记重复提交了在途首字慢样本")
	case <-time.After(5 * time.Second):
		t.Error("完成补记被阻塞")
	}
	close(p.release)
	<-observed
	if action := <-done; action != gatewaydispatch.FirstByteDeadlineActionContinue || f.firstSlowCalls != 1 || f.degradedCalls != 1 {
		t.Fatalf("断开后不应继续切号，动作 %v，慢样本 %d，查询 %d", action, f.firstSlowCalls, f.degradedCalls)
	}
}

// 用真实 HTTP/1.1 连接区分读完业务内容立即关闭与读到 EOF。首字耗时由
// 响应处理结果提供，慢样本、达标恢复和降级状态查询走实际 Redis 适配器。
func TestSpeedFirstDeliveredResponseSampling(t *testing.T) {
	for _, tc := range []struct {
		name                      string
		stream, closeAfterPayload bool
	}{
		{"JSON读到EOF", false, false},
		{"JSON读完即关闭", false, true},
		{"SSE读到EOF", true, false},
		{"SSE读完结束事件即关闭", true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db := miniredis.RunT(t)
			client := redis.NewClient(&redis.Options{Addr: db.Addr()})
			t.Cleanup(func() { _ = client.Close() })
			store, err := gatewayproxyhealth.NewRedisRuntimeStateStore(client, "test", "speed")
			if err != nil {
				t.Fatal(err)
			}
			port := chainLatencyDegradationPort{service: gatewayproxyhealth.NewLatencyDegradationService(store, nil, gatewayproxyhealth.LatencyDegradationOptions{})}
			for i, ms := range []int64{45000, 45000, 500, 500, 500} {
				loop, _ := w1DeepDeadlineLoop(t, &w1DeepLatencyFake{}, 1)
				loop.c.engine.Latency = port
				current := loop.current
				current.NormalRouteSpeedFirstConfig = w4bSpeedFirstConfig(30000, map[string]any{
					"slowTriggerCount": int64(2), "recoverySuccessCount": int64(3),
				})
				loop.beginSpeedFirstCycle()
				account := current.Accounts[0]
				runSpeedFirstDelivery(t, tc.stream, tc.closeAfterPayload, func(ctx context.Context) {
					loop.observeSpeedFirstResponseOutcome(ctx, current, gatewaydispatch.UpstreamDispatchResult{
						Account: account, Response: gatewaydispatch.NewGatewayUpstreamResponseForTransform(http.StatusOK, nil, nil),
					}, gatewayresponse.UpstreamResponseHandlingResult{FirstTokenMs: &ms, ProtocolValidatedSuccess: true})
				})
				got, err := port.IsAccountLatencyDegradedAsync(context.Background(), account, loop.speedFirstLatencyScopeOf(current), current.NormalRouteSpeedFirstConfig)
				if want := i >= 1 && i < 4; err != nil || got != want {
					t.Fatalf("第 %d 次响应后降级状态为 %v，期望 %v，查询错误 %v", i+1, got, want, err)
				}
			}
		})
	}
}

func runSpeedFirstDelivery(t *testing.T, stream, closeAfterPayload bool, observe func(context.Context)) {
	t.Helper()
	payload := "{}"
	if stream {
		payload = "data: [DONE]\n\n"
	}
	done := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer close(done)
		writer := gatewaypreauth.NewTrackingWriter(w)
		if stream {
			writer.Header().Set("Content-Type", "text/event-stream")
			if _, err := io.WriteString(writer, payload); err != nil {
				t.Error(err)
				return
			}
			gatewayresponse.FlushGateway(writer)
		} else if err := gatewayresponse.SendFullyBufferedNonStreamBody(gatewayresponse.NonStreamPipeInput{
			Downstream: gatewayresponse.StreamDownstream{Res: writer},
		}, []byte(payload)); err != nil {
			t.Error(err)
			return
		}
		if closeAfterPayload {
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
				t.Error("客户端关闭后服务端未收到取消")
				return
			}
		} else if err := r.Context().Err(); err != nil {
			t.Errorf("读到 EOF 前请求意外取消：%v", err)
		}
		observe(r.Context())
	}))
	defer server.Close()
	client := server.Client()
	client.Timeout = 10 * time.Second
	resp, err := client.Post(server.URL, "application/json", http.NoBody)
	if err != nil {
		t.Fatal(err)
	}
	var body io.Reader = resp.Body
	if closeAfterPayload {
		body = io.LimitReader(body, int64(len(payload)))
	}
	data, err := io.ReadAll(body)
	_ = resp.Body.Close()
	if err != nil || resp.StatusCode != http.StatusOK || string(data) != payload {
		t.Fatalf("响应不完整，状态码 %d，正文 %q，错误 %v", resp.StatusCode, data, err)
	}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("等待样本结算超时")
	}
}
