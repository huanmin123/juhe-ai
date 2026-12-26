package main

import (
	"context"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/huanminabc/juhe-ai/backend-go-platform/supervisor"
)

const observationSSEFrame = "data: first\n\n"

// O1/T367：回环演练只观察 supervisor 返回和监听接替。客户端主动断流，
// 不推断容器退出码、SIGKILL 或外部 owner 租约接管。
func TestObservationShutdownLongSSEAndSlowClose(t *testing.T) {
	const budget = 100 * time.Millisecond
	t355SetDrainBudgets(t, budget)
	logs := t355CaptureDefaultLogger(t)
	active := &activeConnCounter{}
	server, listener, serveErr := t355NewTrackedServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = io.WriteString(w, observationSSEFrame)
		w.(http.Flusher).Flush()
		<-r.Context().Done()
	}), active)
	defer server.Close()
	health, _, healthErr := t355NewTrackedServer(t, http.NotFoundHandler(), &activeConnCounter{})
	defer health.Close()
	addr := listener.Addr().String()
	client := &http.Client{Transport: &http.Transport{DisableKeepAlives: true}, Timeout: 10 * time.Second}
	resp, err := client.Get("http://" + addr + "/stream")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	buf := make([]byte, len(observationSSEFrame))
	if _, err := io.ReadFull(resp.Body, buf); err != nil || string(buf) != observationSSEFrame {
		t.Fatalf("SSE first frame=%q err=%v", buf, err)
	}

	closeStarted := make(chan struct{})
	release := make(chan struct{})
	unblock := sync.OnceFunc(func() { close(release) })
	components := appendHTTPDrainLast([]supervisor.Component{{
		Name: "slow dependency", Run: ddWaitContextDone,
		Close: func() error {
			close(closeStarted)
			<-release
			return nil
		},
	}}, func() error {
		return shutdownGatewayHTTPServers(gatewayHTTPServers{
			mainServer: server, mainServeErr: serveErr, mainActiveConns: active,
			healthServer: health, healthServeErr: healthErr,
		})
	})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	done := make(chan struct{})
	var runErr error
	go func() {
		defer close(done)
		runErr = supervisor.Run(ctx, components, slog.Default())
	}()
	defer func() {
		unblock()
		select {
		case <-done:
		case <-time.After(2 * time.Second):
			t.Error("supervisor did not return after release")
		}
	}()
	select {
	case <-closeStarted:
	case <-time.After(2 * time.Second):
		t.Fatal("dependency Close was not reached")
	}
	drain := time.Since(start)
	select {
	case <-done:
		t.Fatalf("returned during blocked Close: %v", runErr)
	case <-time.After(budget):
	}
	unblock()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("supervisor did not return")
	}
	elapsed := time.Since(start)
	// supervisor 只记录 Close 错误，不上抛。
	if runErr != nil || strings.Contains(logs.String(), "level=ERROR") ||
		!strings.Contains(logs.String(), "gateway_shutdown_drain_budget_exceeded") ||
		!strings.Contains(logs.String(), "activeConnections=1") || active.load() != 1 {
		t.Fatalf("supervisor=%v active=%d logs=%s", runErr, active.load(), logs)
	}
	t.Logf("HTTP drain=%v, slow Close=%v, supervisor returned nil after %v, active SSE=%d", drain, elapsed-drain, elapsed, active.load())
	if err := resp.Body.Close(); err != nil {
		t.Fatal(err)
	}
	t355AwaitCount(t, active, 0)

	next, err := net.Listen("tcp", addr)
	if err != nil {
		t.Fatalf("rebind after client disconnect: %v", err)
	}
	defer next.Close()
	successor := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	})}
	defer successor.Close()
	go successor.Serve(next)
	probe, err := client.Get("http://" + addr + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Body.Close()
	if probe.StatusCode != http.StatusNoContent {
		t.Fatalf("successor status=%d", probe.StatusCode)
	}
	t.Logf("after disconnect: active SSE=0, same-address successor HTTP %d", probe.StatusCode)
}
