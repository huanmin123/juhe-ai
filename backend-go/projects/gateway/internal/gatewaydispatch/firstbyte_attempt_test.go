package gatewaydispatch

import (
	"context"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// 首字计时器先启动决策，200 在决策完成前返回。只转交这一个决定，
// 不能在响应头到达时退槽，也不能因正文重复调用而再次采样。
func TestSpeedFirstStreamHeaderDecisionContinues(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	ready, resume := make(chan struct{}), make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-ready:
		case <-r.Context().Done():
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(200)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}))
	defer server.Close()
	var calls, releases atomic.Int32
	var decision attemptFirstByteDecision
	coordinator := NewNormalRouteFirstByteAttemptCoordinator()
	defer coordinator.Supersede()
	handler := decision.handler(func(input FirstByteDeadlineDecisionInput) FirstByteDeadlineAction {
		calls.Add(1)
		input.OnCutoverResult(func(keep bool) {
			if !keep {
				coordinator.Supersede()
			}
		})
		coordinator.AttachReservation(&SpeedFirstCutoverReservationView{
			TargetAccountIDValue: "target", ReleaseFunc: func() { releases.Add(1) },
		})
		close(ready)
		select {
		case <-resume:
		case <-ctx.Done():
		}
		return FirstByteDeadlineActionAbort
	})
	ms := int64(5)
	response, err := RequestUpstream(ctx, server.URL, UpstreamRequestOptions{
		Method: http.MethodGet, FirstByteDeadlineMs: &ms, FirstByteDeadlineTransport: "stream",
		OnFirstByteDeadline: handler,
	}, TransportDeps{})
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if !coordinator.CanCutover() || releases.Load() != 0 {
		t.Fatal("200 prematurely released reservation")
	}
	bodyAction := make(chan FirstByteDeadlineAction, 1)
	go func() {
		bodyAction <- handler(FirstByteDeadlineDecisionInput{Transport: "stream"})
	}()
	close(resume)
	select {
	case action := <-bodyAction:
		if action != FirstByteDeadlineActionAbort || calls.Load() != 1 {
			t.Fatalf("action=%q calls=%d", action, calls.Load())
		}
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	view := coordinator.TransferForCutover()
	if view == nil || view.TargetAccountIDValue != "target" {
		t.Fatal("lost reservation")
	}
	view.ReleaseFunc()
	coordinator.Supersede()
	if releases.Load() != 1 {
		t.Fatalf("released %d times", releases.Load())
	}
}
