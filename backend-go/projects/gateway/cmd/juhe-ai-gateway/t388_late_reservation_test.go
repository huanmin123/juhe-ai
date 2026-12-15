package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-gateway/internal/gatewaydispatch"
)

// 每次未出站退还模拟同一原子操作释放并发槽和当前 RPM 窗口的预记。
type t388ReservationStore struct {
	acquired atomic.Int32
	released atomic.Int32
	refunded atomic.Int32
}

func (*t388ReservationStore) LoadCurrentAsync(context.Context, []string) (map[string]int, error) {
	return map[string]int{}, nil
}
func (*t388ReservationStore) LoadCurrentByLaneAsync(context.Context, []string, string) (map[string]int, error) {
	return map[string]int{}, nil
}
func (*t388ReservationStore) LoadCurrentRPMAsync(context.Context, []string) (map[string]gatewaydispatch.AccountRPMState, error) {
	return map[string]gatewaydispatch.AccountRPMState{}, nil
}
func (s *t388ReservationStore) TryAcquireAsync(_ context.Context, _ string, _ int, _ gatewaydispatch.AccountConcurrencyAcquireOptions) (gatewaydispatch.ConcurrencySlot, error) {
	s.acquired.Add(1)
	return gatewaydispatch.ConcurrencySlot{Acquired: true,
		Release:       func() { s.released.Add(1) },
		ReleaseUnused: func() { s.released.Add(1); s.refunded.Add(1) },
	}, nil
}

type t388RequestResult struct {
	response *gatewaydispatch.GatewayUpstreamResponse
	err      error
}

func t388Await[T any](t *testing.T, ch <-chan T, what string) T {
	t.Helper()
	select {
	case value := <-ch:
		return value
	case <-time.After(3 * time.Second):
		t.Fatalf("等待 %s 超时", what)
		var zero T
		return zero
	}
}

// 真实 transport 将 input 直接交给真实链面闭包；在闭包已经预占、返回
// transport 前控制响应头到达。正文保持打开，验证清理不依赖流结束。
func TestT388LateReservationHeaderRace(t *testing.T) {
	for _, kind := range []string{"first_byte", "total_time"} {
		for _, winner := range []bool{false, true} {
			name := kind + "/header_wins"
			if winner {
				name = kind + "/deadline_wins"
			}
			t.Run(name, func(t *testing.T) {
				store := &t388ReservationStore{}
				loop := totalDeadlineLoop(t, &speedFirstTotalTimeFake{degraded: map[string]bool{"acc_1": true}})
				loop.c.engine.Concurrency = store
				loop.beginSpeedFirstCycle()
				defer loop.releasePendingSpeedFirstReservation()
				coordinator := gatewaydispatch.NewNormalRouteFirstByteAttemptCoordinator()
				account := gatewaydispatch.AccountCandidate{ID: "acc_1", Name: "慢账户"}
				ready := make(chan gatewaydispatch.FirstByteDeadlineAction, 1)
				allowReturn, allowHeaders, allowBody := make(chan struct{}), make(chan struct{}), make(chan struct{})
				var returnOnce, headerOnce, bodyOnce sync.Once
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					select {
					case <-allowHeaders:
					case <-r.Context().Done():
						return
					}
					w.WriteHeader(http.StatusOK)
					_, _ = io.WriteString(w, "partial")
					w.(http.Flusher).Flush()
					select {
					case <-allowBody:
					case <-r.Context().Done():
						return
					}
					_, _ = io.WriteString(w, "-done")
				}))
				defer func() {
					returnOnce.Do(func() { close(allowReturn) })
					headerOnce.Do(func() { close(allowHeaders) })
					bodyOnce.Do(func() { close(allowBody) })
					server.Close()
				}()
				deadline := int64(10)
				opts := gatewaydispatch.UpstreamRequestOptions{Method: http.MethodGet}
				if kind == "first_byte" {
					closure := loop.onNormalRouteFirstByteDeadline(context.Background(), loop.current)
					opts.FirstByteDeadlineMs = &deadline
					opts.OnFirstByteDeadline = func(input gatewaydispatch.FirstByteDeadlineDecisionInput) gatewaydispatch.FirstByteDeadlineAction {
						action := closure(input, account, t301FirstByteDeadline(), coordinator)
						ready <- action
						<-allowReturn
						return action
					}
				} else {
					closure := loop.onNormalRouteTotalTimeDeadline(context.Background(), loop.current)
					opts.TotalTimeDeadlineMs = &deadline
					opts.OnTotalTimeDeadline = func(input gatewaydispatch.TotalTimeDeadlineDecisionInput) gatewaydispatch.FirstByteDeadlineAction {
						action := closure(input, account, deadline)
						ready <- action
						<-allowReturn
						return action
					}
				}
				result := make(chan t388RequestResult, 1)
				go func() {
					response, err := gatewaydispatch.RequestUpstream(context.Background(), server.URL, opts, gatewaydispatch.TransportDeps{})
					result <- t388RequestResult{response, err}
				}()
				if action := t388Await(t, ready, "切号决策"); action != gatewaydispatch.FirstByteDeadlineActionAbort {
					t.Fatalf("切号决策 = %q", action)
				}
				if got := store.acquired.Load(); got != 1 {
					t.Fatalf("预占数量 = %d", got)
				}
				if winner {
					returnOnce.Do(func() { close(allowReturn) })
					got := t388Await(t, result, "计时器中止")
					if got.err == nil {
						got.response.Body.Close()
						t.Fatal("计时器获胜应中止请求")
					}
					if store.released.Load() != 0 || store.refunded.Load() != 0 {
						t.Fatal("获胜预留被提前释放")
					}
					if kind == "first_byte" {
						if view := coordinator.TransferForCutover(); view == nil || view.TargetAccountIDValue != "acc_2" {
							t.Fatalf("首字预留无法转移: %+v", view)
						}
					} else {
						signal, reservation := loop.takeSpeedFirstTotalTimeCutover()
						if signal == nil || reservation == nil || reservation.TargetAccountID() != "acc_2" {
							t.Fatalf("总时间预留无效: %+v %+v", signal, reservation)
						}
						reservation.Abort()
					}
					return
				}
				headerOnce.Do(func() { close(allowHeaders) })
				got := t388Await(t, result, "响应头")
				if got.err != nil {
					t.Fatalf("响应头错误: %v", got.err)
				}
				defer got.response.Body.Close()
				returnOnce.Do(func() { close(allowReturn) })
				until := time.Now().Add(2 * time.Second)
				for store.refunded.Load() == 0 && time.Now().Before(until) {
					time.Sleep(time.Millisecond)
				}
				if released, refunded := store.released.Load(), store.refunded.Load(); released != 1 || refunded != 1 {
					t.Fatalf("长流未结束前应退槽和同窗 RPM 各一次，got %d/%d", released, refunded)
				}
				loop.releasePendingSpeedFirstReservation()
				coordinator.ReleaseReservation()
				if released, refunded := store.released.Load(), store.refunded.Load(); released != 1 || refunded != 1 {
					t.Fatalf("重复收尾必须幂等，got %d/%d", released, refunded)
				}
				bodyOnce.Do(func() { close(allowBody) })
				body, err := io.ReadAll(got.response.Body)
				if err != nil || string(body) != "partial-done" {
					t.Fatalf("body = %q err = %v", body, err)
				}
			})
		}
	}
}

// 第一次占槽等待期间允许另一个同轮决策完成，精确模拟旧跳比新跳晚登记。
type t388FirstAcquireBlocked struct {
	t388ReservationStore
	calls   atomic.Int32
	entered chan struct{}
	allow   chan struct{}
}

func (s *t388FirstAcquireBlocked) TryAcquireAsync(ctx context.Context, id string, limit int, opts gatewaydispatch.AccountConcurrencyAcquireOptions) (gatewaydispatch.ConcurrencySlot, error) {
	if s.calls.Add(1) == 1 {
		close(s.entered)
		<-s.allow
	}
	return s.t388ReservationStore.TryAcquireAsync(ctx, id, limit, opts)
}

func TestT388LateReservationOlderTotalTimeDecisionCannotReplaceNewer(t *testing.T) {
	store := &t388FirstAcquireBlocked{entered: make(chan struct{}), allow: make(chan struct{})}
	loop := totalDeadlineLoop(t, &speedFirstTotalTimeFake{degraded: map[string]bool{"acc_1": true}})
	loop.c.engine.Concurrency = store
	loop.beginSpeedFirstCycle()
	defer loop.releasePendingSpeedFirstReservation()
	closure := loop.onNormalRouteTotalTimeDeadline(context.Background(), loop.current)
	account := gatewaydispatch.AccountCandidate{ID: "acc_1", Name: "慢账户"}
	allowHeaders, allowBody := make(chan struct{}), make(chan struct{})
	var headerOnce, bodyOnce, acquireOnce sync.Once
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-allowHeaders:
		case <-r.Context().Done():
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "partial")
		w.(http.Flusher).Flush()
		select {
		case <-allowBody:
		case <-r.Context().Done():
			return
		}
	}))
	defer func() {
		acquireOnce.Do(func() { close(store.allow) })
		headerOnce.Do(func() { close(allowHeaders) })
		bodyOnce.Do(func() { close(allowBody) })
		server.Close()
	}()
	deadline := int64(10)
	result := make(chan t388RequestResult, 1)
	go func() {
		response, err := gatewaydispatch.RequestUpstream(context.Background(), server.URL, gatewaydispatch.UpstreamRequestOptions{
			Method: http.MethodGet, TotalTimeDeadlineMs: &deadline,
			OnTotalTimeDeadline: func(input gatewaydispatch.TotalTimeDeadlineDecisionInput) gatewaydispatch.FirstByteDeadlineAction {
				return closure(input, account, deadline)
			},
		}, gatewaydispatch.TransportDeps{})
		result <- t388RequestResult{response, err}
	}()
	t388Await(t, store.entered, "旧决策占槽")
	headerOnce.Do(func() { close(allowHeaders) })
	got := t388Await(t, result, "旧跳响应头")
	if got.err != nil {
		t.Fatalf("响应头错误: %v", got.err)
	}
	defer got.response.Body.Close()
	// 新决策在旧决策的占槽 IO 尚未返回时发布自己的预留。
	if action := closure(gatewaydispatch.TotalTimeDeadlineDecisionInput{ElapsedMs: 25}, account, deadline); action != gatewaydispatch.FirstByteDeadlineActionAbort {
		t.Fatalf("新决策 = %q", action)
	}
	loop.speedFirstStateMu.Lock()
	newReservation := loop.speedFirstTotalTimeReservation
	newSignal := loop.speedFirstTotalTimeCutoverSignal
	loop.speedFirstStateMu.Unlock()
	if newReservation == nil || newSignal == nil {
		t.Fatal("新决策未发布预留")
	}
	acquireOnce.Do(func() { close(store.allow) })
	until := time.Now().Add(2 * time.Second)
	for store.refunded.Load() == 0 && time.Now().Before(until) {
		time.Sleep(time.Millisecond)
	}
	loop.speedFirstStateMu.Lock()
	currentReservation := loop.speedFirstTotalTimeReservation
	currentSignal := loop.speedFirstTotalTimeCutoverSignal
	loop.speedFirstStateMu.Unlock()
	if currentReservation != newReservation || currentSignal != newSignal {
		t.Fatal("迟到的旧决策覆盖或清除了同轮新决策")
	}
	if released, refunded := store.released.Load(), store.refunded.Load(); released != 1 || refunded != 1 {
		t.Fatalf("只应退还旧预留，released/refunded = %d/%d", released, refunded)
	}
}
