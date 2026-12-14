package main

// T355 关停排空预算用尽降级测试（契约见 docs/architecture/Go三项目架构基线.md
// §6「gateway 进程关停契约」）：
// - 主端点 Shutdown 预算用尽（context.DeadlineExceeded）是「有界排空、超预
//   算截断」的既定结果而非运行失败：记恰好一条 WARN
//   gateway_shutdown_drain_budget_exceeded 后继续有序关闭（J3b 管理别名与
//   health 监听关闭、回收主端点 Serve 结果），返回 nil；
// - 主端点 Serve 异常返回（非 http.ErrServerClosed）仍以错误返回，走
//   failRuntime 分类不随本修复放宽；
// - 在途连接计数按连接去重：单条在途连接读 1，连接经 idle 后关闭、响应后
//   直接关连、被 Hijack 三条路径结束后都归零。

import (
	"bytes"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// t355SetDrainBudgets 在测试期间替换三段排空预算，t.Cleanup 恢复原值。预算
// 是包级变量，仅供白盒测试注入短预算；包内测试默认串行执行（无 t.Parallel），
// 与本包 slog.SetDefault 注入（chain_failure_dispatch_test.go 同款）一致的
// 保存 → 替换 → 清理收口。
func t355SetDrainBudgets(t *testing.T, mainBudget time.Duration) {
	t.Helper()
	savedMain := mainEndpointDrainBudget
	savedJ3b := j3bManagementDrainBudget
	savedHealth := healthEndpointDrainBudget
	mainEndpointDrainBudget = mainBudget
	j3bManagementDrainBudget = 500 * time.Millisecond
	healthEndpointDrainBudget = 500 * time.Millisecond
	t.Cleanup(func() {
		mainEndpointDrainBudget = savedMain
		j3bManagementDrainBudget = savedJ3b
		healthEndpointDrainBudget = savedHealth
	})
}

// t355CaptureDefaultLogger 把 slog.Default() 换成写入缓冲的文本 handler 并在
// 测试结束后恢复，返回缓冲供断言 WARN 事件。
func t355CaptureDefaultLogger(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buffer bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buffer, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &buffer
}

// t355NewTrackedServer 组装带在途连接计数的监听 HTTP server，计数钩子与
// main.go 装配同款（activeConnCounter.setState）。
func t355NewTrackedServer(t *testing.T, handler http.Handler, counter *activeConnCounter) (*http.Server, net.Listener, chan error) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	server := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
		ConnState:         counter.setState,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(listener) }()
	return server, listener, serveErr
}

// t355WaitHandlerReached 等待阻塞 handler 进入（StateActive 已触发，计数已
// 反映在途连接）。
func t355WaitHandlerReached(t *testing.T, reached chan struct{}) {
	t.Helper()
	select {
	case <-reached:
	case <-time.After(2 * time.Second):
		t.Fatal("handler was never reached")
	}
}

// t355AwaitCount 在 2 秒内等待计数到达期望值，超时则以当前读数失败。
func t355AwaitCount(t *testing.T, counter *activeConnCounter, want int64) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		current := counter.load()
		if current == want {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("activeConnections=%d，期望 %d", current, want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// TestT355ShutdownDrainBudgetExceededContinuesGracefulClose 钉住 T355 核心
// 行为：主端点有超过注入预算的在途请求时，shutdownGatewayHTTPServers 记恰
// 好一条 WARN（activeConnections 为仍在途的连接数）后继续关闭 J3b 与 health
// 监听并返回 nil。修复前该用例失败（预算用尽按运行失败返回错误、无 WARN）。
func TestT355ShutdownDrainBudgetExceededContinuesGracefulClose(t *testing.T) {
	t355SetDrainBudgets(t, 200*time.Millisecond)
	logBuffer := t355CaptureDefaultLogger(t)

	mainActiveConns := &activeConnCounter{}
	reached := make(chan struct{})
	release := make(chan struct{})
	mainServer, mainListener, mainServeErr := t355NewTrackedServer(t,
		http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
			close(reached)
			<-release
			response.WriteHeader(http.StatusOK)
		}), mainActiveConns)
	j3bManagementServer, j3bListener, j3bServeErr := t355NewTrackedServer(t,
		http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
			response.WriteHeader(http.StatusOK)
		}), &activeConnCounter{})
	healthServer, healthListener, healthServeErr := t355NewTrackedServer(t,
		http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) {
			response.WriteHeader(http.StatusOK)
		}), &activeConnCounter{})

	requestDone := make(chan struct{})
	go func() {
		defer close(requestDone)
		client := &http.Client{Timeout: 10 * time.Second}
		response, err := client.Get("http://" + mainListener.Addr().String() + "/")
		if err != nil {
			t.Errorf("in-flight request failed: %v", err)
			return
		}
		_ = response.Body.Close()
	}()
	t355WaitHandlerReached(t, reached)

	err := shutdownGatewayHTTPServers(gatewayHTTPServers{
		mainServer:            mainServer,
		mainServeErr:          mainServeErr,
		mainActiveConns:       mainActiveConns,
		j3bManagementServer:   j3bManagementServer,
		j3bManagementServeErr: j3bServeErr,
		healthServer:          healthServer,
		healthServeErr:        healthServeErr,
	})
	if err != nil {
		close(release)
		t.Fatalf("预算用尽应继续有序关闭并返回 nil，实际错误: %v", err)
	}
	close(release)
	<-requestDone

	// 恰好一条 WARN，事件名与字段齐备；预算用尽时点只有这一条在途连接。
	logs := logBuffer.String()
	if warnCount := strings.Count(logs, "gateway_shutdown_drain_budget_exceeded"); warnCount != 1 {
		t.Fatalf("期望恰好一条 WARN 事件，实际 %d 条\nlogs=%s", warnCount, logs)
	}
	if !strings.Contains(logs, "level=WARN") {
		t.Fatalf("预算用尽事件应以 WARN 级别记录\nlogs=%s", logs)
	}
	if !strings.Contains(logs, "budget=200ms") {
		t.Fatalf("WARN 缺少注入的 budget 字段\nlogs=%s", logs)
	}
	if !strings.Contains(logs, "elapsedMs=") {
		t.Fatalf("WARN 缺少 elapsedMs 字段\nlogs=%s", logs)
	}
	activeConnectionsMatch := regexp.MustCompile(`activeConnections=(-?\d+)`).FindStringSubmatch(logs)
	if activeConnectionsMatch == nil {
		t.Fatalf("WARN 缺少 activeConnections 字段\nlogs=%s", logs)
	}
	if value, parseErr := strconv.ParseInt(activeConnectionsMatch[1], 10, 64); parseErr != nil || value != 1 {
		t.Fatalf("activeConnections=%q，预算用尽时只有一条在途连接，应读 1", activeConnectionsMatch[1])
	}
	elapsedMatch := regexp.MustCompile(`elapsedMs=(\d+)`).FindStringSubmatch(logs)
	if elapsedMatch == nil {
		t.Fatalf("WARN 缺少 elapsedMs 字段\nlogs=%s", logs)
	}
	if elapsed, parseErr := strconv.ParseInt(elapsedMatch[1], 10, 64); parseErr != nil || elapsed < 200 {
		t.Fatalf("elapsedMs=%q，应不小于注入的 200ms 预算", elapsedMatch[1])
	}

	// J3b 管理别名与 health 监听已随后续步骤关闭。
	if _, dialErr := net.DialTimeout("tcp", j3bListener.Addr().String(), 200*time.Millisecond); dialErr == nil {
		t.Fatal("J3b management listener still accepting connections after shutdown")
	}
	if _, dialErr := net.DialTimeout("tcp", healthListener.Addr().String(), 200*time.Millisecond); dialErr == nil {
		t.Fatal("health listener still accepting connections after shutdown")
	}
}

// TestT355MainServeErrorStillReturnsError 钉住运行失败分类不被放宽：主端点
// Serve 异常返回（非 http.ErrServerClosed）仍以可鉴别消息返回错误。
func TestT355MainServeErrorStillReturnsError(t *testing.T) {
	mainServeErr := make(chan error, 1)
	mainServeErr <- errors.New("boom: http: ServeMux handler panicked")
	servers := gatewayHTTPServers{
		mainServer:   &http.Server{},
		mainServeErr: mainServeErr,
	}
	err := shutdownGatewayHTTPServers(servers)
	if err == nil {
		t.Fatal("shutdown returned nil, want wrapped serve error")
	}
	if want := "gateway system api endpoint stopped: boom: http: ServeMux handler panicked"; err.Error() != want {
		t.Fatalf("error=%q want=%q", err.Error(), want)
	}
}

// t355CloseFailListener 让 Shutdown 关闭监听器时返回错误（非 deadline），
// 用于钉住「非预算用尽的关停失败仍按运行失败返回错误」。
type t355CloseFailListener struct{ net.Listener }

func (l t355CloseFailListener) Close() error {
	_ = l.Listener.Close()
	return errors.New("listener close boom")
}

// TestT355MainListenerCloseErrorStillFails 钉住运行失败分类不被放宽：主端点
// Shutdown 关闭监听器失败（非预算用尽）时，错误必须带原始原因返回给调用方，
// 由 failRuntime 走 ERROR + exit 1。
func TestT355MainListenerCloseErrorStillFails(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	server := &http.Server{
		Handler:           http.HandlerFunc(func(response http.ResponseWriter, _ *http.Request) { response.WriteHeader(http.StatusOK) }),
		ReadHeaderTimeout: time.Second,
	}
	serveErr := make(chan error, 1)
	go func() { serveErr <- server.Serve(t355CloseFailListener{Listener: listener}) }()
	// 先完成一条请求，确保 Serve 已把监听器登记进 Server（否则 Shutdown 可能
	// 先于 Serve 启动、看不到监听器而返回 nil，路径不成立）。
	response, requestErr := http.Get("http://" + listener.Addr().String() + "/")
	if requestErr != nil {
		t.Fatalf("预热请求失败: %v", requestErr)
	}
	_ = response.Body.Close()
	err = shutdownGatewayHTTPServers(gatewayHTTPServers{mainServer: server, mainServeErr: serveErr})
	if err == nil {
		t.Fatal("监听器关闭失败应按运行失败返回错误")
	}
	if want := "shutdown gateway system api endpoint: listener close boom"; err.Error() != want {
		t.Fatalf("error=%q want=%q", err.Error(), want)
	}
}

// TestT355ActiveConnsCountPerConnection 钉住计数按连接去重：handler 执行期间
// 单条连接读 1（不是 New 与 Active 各记一次），连接结束后归零；覆盖连接经
// idle 后关闭、响应后直接关连（Connection: close，不经过 StateIdle）、被
// Hijack 三条路径。按「New / Active 加一、其余减一」的写法在途读 2，且后两条
// 路径净剩 +1。
func TestT355ActiveConnsCountPerConnection(t *testing.T) {
	newServer := func(t *testing.T, handler http.HandlerFunc) (*http.Server, net.Listener, *activeConnCounter, *atomic.Int64) {
		t.Helper()
		counter := &activeConnCounter{}
		// handlerRead 记录 handler 执行期间的计数读数（handler 跑在服务端
		// goroutine，不能在其中调用 t.Fatalf）。
		handlerRead := &atomic.Int64{}
		server, listener, _ := t355NewTrackedServer(t, http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
			handlerRead.Store(counter.load())
			handler(response, request)
		}), counter)
		t.Cleanup(func() { _ = server.Close() })
		return server, listener, counter, handlerRead
	}

	assertSingleInFlight := func(t *testing.T, handlerRead *atomic.Int64) {
		t.Helper()
		if got := handlerRead.Load(); got != 1 {
			t.Fatalf("handler 执行期间单条在途连接应读 1，实际 %d", got)
		}
	}

	t.Run("keep-alive 连接空闲后关闭", func(t *testing.T) {
		_, listener, counter, handlerRead := newServer(t, func(response http.ResponseWriter, _ *http.Request) {
			response.WriteHeader(http.StatusOK)
		})
		client := &http.Client{Timeout: 5 * time.Second}
		response, err := client.Get("http://" + listener.Addr().String() + "/")
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		_ = response.Body.Close()
		assertSingleInFlight(t, handlerRead)
		// 连接回到 idle 即不再是在途；关闭 keep-alive 空闲连接让它走到 StateClosed。
		client.CloseIdleConnections()
		t355AwaitCount(t, counter, 0)
	})

	t.Run("响应后直接关连", func(t *testing.T) {
		_, listener, counter, handlerRead := newServer(t, func(response http.ResponseWriter, _ *http.Request) {
			response.WriteHeader(http.StatusOK)
		})
		request, err := http.NewRequest(http.MethodGet, "http://"+listener.Addr().String()+"/", nil)
		if err != nil {
			t.Fatalf("new request: %v", err)
		}
		request.Close = true
		response, err := http.DefaultClient.Do(request)
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		_ = response.Body.Close()
		assertSingleInFlight(t, handlerRead)
		t355AwaitCount(t, counter, 0)
	})

	t.Run("keep-alive 复用连接", func(t *testing.T) {
		_, listener, counter, handlerRead := newServer(t, func(response http.ResponseWriter, _ *http.Request) {
			response.WriteHeader(http.StatusOK)
		})
		client := &http.Client{Timeout: 5 * time.Second}
		// 第一条请求结束后连接回到 idle（计数归零），复用同一连接再发一条：
		// 计数必须重新加到 1；只在 StateNew 加一的写法第二次会读 0。
		for i := 1; i <= 2; i++ {
			response, err := client.Get("http://" + listener.Addr().String() + "/")
			if err != nil {
				t.Fatalf("第 %d 次请求失败: %v", i, err)
			}
			_ = response.Body.Close()
			if got := handlerRead.Load(); got != 1 {
				t.Fatalf("第 %d 次请求期间单条在途连接应读 1，实际 %d", i, got)
			}
		}
		client.CloseIdleConnections()
		t355AwaitCount(t, counter, 0)
	})

	t.Run("被 Hijack", func(t *testing.T) {
		_, listener, counter, handlerRead := newServer(t, func(response http.ResponseWriter, _ *http.Request) {
			conn, _, err := response.(http.Hijacker).Hijack()
			if err != nil {
				return
			}
			_, _ = fmt.Fprint(conn, "HTTP/1.1 200 OK\r\nContent-Length: 0\r\n\r\n")
			_ = conn.Close()
		})
		response, err := http.Get("http://" + listener.Addr().String() + "/")
		if err != nil {
			t.Fatalf("request failed: %v", err)
		}
		_ = response.Body.Close()
		assertSingleInFlight(t, handlerRead)
		t355AwaitCount(t, counter, 0)
	})
}
