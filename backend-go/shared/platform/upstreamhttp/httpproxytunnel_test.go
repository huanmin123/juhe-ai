package upstreamhttp

import (
	"bufio"
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"
)

func startEchoTarget(t *testing.T) (addr string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen echo target: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer conn.Close()
				_, _ = io.Copy(conn, conn)
			}()
		}
	}()
	return listener.Addr().String()
}

type connectProxyOptions struct {
	status      int
	rawStatus   string
	requireAuth string
}

// startConnectProxy 是测试用最小 HTTP 代理：解析 CONNECT 后按 options 返回
// 状态（200 时拨通目标并双向转发）。
func startConnectProxy(t *testing.T, options connectProxyOptions) (addr string, authSeen *string) {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen proxy: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	var authMu sync.Mutex
	seen := ""
	authSeen = &seen
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				requestLine, readErr := reader.ReadString('\n')
				if readErr != nil {
					return
				}
				authorization := ""
				for {
					line, headerErr := reader.ReadString('\n')
					if headerErr != nil {
						return
					}
					if line == "\r\n" || line == "\n" {
						break
					}
					if name, value, ok := strings.Cut(line, ":"); ok && strings.EqualFold(strings.TrimSpace(name), "Proxy-Authorization") {
						authorization = strings.TrimSpace(value)
					}
				}
				authMu.Lock()
				seen = authorization
				authMu.Unlock()
				if options.rawStatus != "" {
					_, _ = io.WriteString(conn, options.rawStatus)
					return
				}
				status := options.status
				if status == 0 {
					status = http.StatusOK
				}
				if status != http.StatusOK {
					_, _ = fmt.Fprintf(conn, "HTTP/1.1 %d %s\r\nContent-Length: 0\r\nConnection: close\r\n\r\n", status, http.StatusText(status))
					return
				}
				fields := strings.Fields(requestLine)
				if len(fields) < 2 {
					return
				}
				target, dialErr := net.Dial("tcp", fields[1])
				if dialErr != nil {
					_, _ = io.WriteString(conn, "HTTP/1.1 502 Bad Gateway\r\nContent-Length: 0\r\n\r\n")
					return
				}
				defer target.Close()
				_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
				done := make(chan struct{}, 2)
				go func() { _, _ = io.Copy(target, reader); done <- struct{}{} }()
				go func() { _, _ = io.Copy(conn, target); done <- struct{}{} }()
				<-done
			}()
		}
	}()
	return listener.Addr().String(), authSeen
}

func TestProxyTunnelHTTPConnectEcho(t *testing.T) {
	targetAddr := startEchoTarget(t)
	proxyAddr, authSeen := startConnectProxy(t, connectProxyOptions{})
	proxyURL, err := ParseProxyURL("http://user:p%40ss@" + proxyAddr)
	if err != nil {
		t.Fatalf("parse proxy: %v", err)
	}
	dial, err := NewProxyTunnelDialContext(proxyURL, ProxyTunnelDialerOptions{})
	if err != nil {
		t.Fatalf("dialer: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := dial(ctx, "tcp", targetAddr)
	if err != nil {
		t.Fatalf("dial tunnel: %v", err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "ping"); err != nil {
		t.Fatalf("write tunnel: %v", err)
	}
	buffer := make([]byte, 4)
	if _, err := io.ReadFull(conn, buffer); err != nil {
		t.Fatalf("read tunnel: %v", err)
	}
	if string(buffer) != "ping" {
		t.Fatalf("echo = %q, want ping", buffer)
	}
	if *authSeen != "Basic dXNlcjpwQHNz" {
		t.Fatalf("Proxy-Authorization = %q, want basic user:p@ss", *authSeen)
	}
}

// TestProxyTunnelConnectStatusWithoutReasonPhrase 锁定 gorilla v1.5.3 panic
// 场景的同源回归：CONNECT 状态行没有 reason phrase 时，共享 dialer 仍保留
// 数字状态码并返回类型化隧道错误（不是库 panic，也不是不可归因）。
func TestProxyTunnelConnectStatusWithoutReasonPhrase(t *testing.T) {
	proxyAddr, _ := startConnectProxy(t, connectProxyOptions{rawStatus: "HTTP/1.1 407\r\nContent-Length: 0\r\n\r\n"})
	proxyURL, err := ParseProxyURL("http://" + proxyAddr)
	if err != nil {
		t.Fatalf("parse proxy: %v", err)
	}
	dial, err := NewProxyTunnelDialContext(proxyURL, ProxyTunnelDialerOptions{})
	if err != nil {
		t.Fatalf("dialer: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err = dial(ctx, "tcp", "target.example:443")
	var statusErr *ProxyConnectStatusError
	if !errors.As(err, &statusErr) || statusErr.StatusCode != http.StatusProxyAuthRequired {
		t.Fatalf("err = %v, want ProxyConnectStatusError(407)", err)
	}
}

func TestProxyTunnelHTTPSProxyEcho(t *testing.T) {
	targetAddr := startEchoTarget(t)
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect {
			http.Error(w, "CONNECT required", http.StatusMethodNotAllowed)
			return
		}
		target, err := net.Dial("tcp", r.Host)
		if err != nil {
			http.Error(w, "target unavailable", http.StatusBadGateway)
			return
		}
		hijacker, ok := w.(http.Hijacker)
		if !ok {
			target.Close()
			http.Error(w, "hijack unavailable", http.StatusInternalServerError)
			return
		}
		conn, buffered, err := hijacker.Hijack()
		if err != nil {
			target.Close()
			return
		}
		defer conn.Close()
		defer target.Close()
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n")
		done := make(chan struct{}, 2)
		go func() { _, _ = io.Copy(target, buffered); done <- struct{}{} }()
		go func() { _, _ = io.Copy(conn, target); done <- struct{}{} }()
		<-done
	}))
	defer server.Close()
	parsed, err := url.Parse(server.URL)
	if err != nil {
		t.Fatalf("parse tls proxy url: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(server.Certificate())
	dial, err := NewProxyTunnelDialContext(parsed, ProxyTunnelDialerOptions{TLSConfig: &tls.Config{RootCAs: pool}})
	if err != nil {
		t.Fatalf("dialer: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := dial(ctx, "tcp", targetAddr)
	if err != nil {
		t.Fatalf("dial https proxy tunnel: %v", err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "tls-proxy"); err != nil {
		t.Fatalf("write tunnel: %v", err)
	}
	buffer := make([]byte, len("tls-proxy"))
	if _, err := io.ReadFull(conn, buffer); err != nil {
		t.Fatalf("read tunnel: %v", err)
	}
	if string(buffer) != "tls-proxy" {
		t.Fatalf("echo = %q, want tls-proxy", buffer)
	}
}

func TestProxyTunnelTypedFailures(t *testing.T) {
	// 代理主机不可达。
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen closed proxy: %v", err)
	}
	closedAddr := closed.Addr().String()
	_ = closed.Close()
	proxyURL, err := ParseProxyURL("http://" + closedAddr)
	if err != nil {
		t.Fatalf("parse proxy: %v", err)
	}
	dial, err := NewProxyTunnelDialContext(proxyURL, ProxyTunnelDialerOptions{})
	if err != nil {
		t.Fatalf("dialer: %v", err)
	}
	var hostErr *ProxyHostDialError
	if _, err := dial(context.Background(), "tcp", "target.example:443"); !errors.As(err, &hostErr) {
		t.Fatalf("closed proxy err = %v, want ProxyHostDialError", err)
	}

	// https scheme 打到明文 HTTP 代理：TLS 握手失败。
	plain := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer plain.Close()
	plainURL, err := url.Parse(plain.URL)
	if err != nil {
		t.Fatalf("parse plain url: %v", err)
	}
	plainURL.Scheme = "https"
	tlsDial, err := NewProxyTunnelDialContext(plainURL, ProxyTunnelDialerOptions{})
	if err != nil {
		t.Fatalf("tls dialer: %v", err)
	}
	var tlsErr *ProxyTLSHandshakeError
	if _, err := tlsDial(context.Background(), "tcp", "target.example:443"); !errors.As(err, &tlsErr) {
		t.Fatalf("plain-text proxy with https scheme err = %v, want ProxyTLSHandshakeError", err)
	}

	// 未支持 scheme 在构造期拒绝。
	unsupported, err := url.Parse("ftp://proxy.example:21")
	if err != nil {
		t.Fatalf("parse unsupported: %v", err)
	}
	if _, err := NewProxyTunnelDialContext(unsupported, ProxyTunnelDialerOptions{}); !errors.Is(err, ErrProxySchemeUnsupported) {
		t.Fatalf("unsupported scheme err = %v, want ErrProxySchemeUnsupported", err)
	}

	// socks5h 走远端 DNS 语义（同一共享 SOCKS5 dialer），构造成功。
	socksURL, err := url.Parse("socks5h://proxy.example:1080")
	if err != nil {
		t.Fatalf("parse socks: %v", err)
	}
	if socksDial, err := NewProxyTunnelDialContext(socksURL, ProxyTunnelDialerOptions{}); err != nil || socksDial == nil {
		t.Fatalf("socks5h dialer err = %v, want non-nil dialer", err)
	}
}

// startSilentConnectProxy 接受连接并读完 CONNECT 头后保持静默，用于覆盖代理
// 黑洞：建立阶段必须在 ConnectTimeout/ctx 取消时退出，不能无限等待响应。
func startSilentConnectProxy(t *testing.T) string {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen silent proxy: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		for {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			go func() {
				defer conn.Close()
				reader := bufio.NewReader(conn)
				for {
					line, readErr := reader.ReadString('\n')
					if readErr != nil || line == "\r\n" || line == "\n" {
						break
					}
				}
				<-t.Context().Done()
			}()
		}
	}()
	return listener.Addr().String()
}

// TestProxyTunnelConnectTimeout 锁定代理主机接受 TCP 后不返回 CONNECT 响应时
// 由 ConnectTimeout 截断，而不是依赖客户端的无限等待（T327 复审 P2）。
func TestProxyTunnelConnectTimeout(t *testing.T) {
	proxyAddr := startSilentConnectProxy(t)
	proxyURL, err := ParseProxyURL("http://" + proxyAddr)
	if err != nil {
		t.Fatalf("parse proxy: %v", err)
	}
	dial, err := NewProxyTunnelDialContext(proxyURL, ProxyTunnelDialerOptions{ConnectTimeout: 150 * time.Millisecond})
	if err != nil {
		t.Fatalf("dialer: %v", err)
	}
	startedAt := time.Now()
	_, err = dial(context.Background(), "tcp", "target.example:443")
	if err == nil {
		t.Fatal("代理黑洞必须超时失败")
	}
	if elapsed := time.Since(startedAt); elapsed > 3*time.Second {
		t.Fatalf("代理黑洞耗时 %v，ConnectTimeout 未生效", elapsed)
	}
	var connectErr *ProxyConnectRequestError
	if !errors.As(err, &connectErr) {
		t.Fatalf("err = %T %v, want ProxyConnectRequestError", err, err)
	}
}

// TestProxyTunnelContextDeadlineKeepsPhaseAttribution 锁定调用方 ctx 先于
// ConnectTimeout 到期时，代理建立阶段仍返回类型化阶段错误，而不是把超时降级
// 成裸 ctx 错误（否则实时链会把代理黑洞记成普通请求超时）。
func TestProxyTunnelContextDeadlineKeepsPhaseAttribution(t *testing.T) {
	proxyAddr := startSilentConnectProxy(t)
	proxyURL, err := ParseProxyURL("http://" + proxyAddr)
	if err != nil {
		t.Fatalf("parse proxy: %v", err)
	}
	dial, err := NewProxyTunnelDialContext(proxyURL, ProxyTunnelDialerOptions{ConnectTimeout: 5 * time.Second})
	if err != nil {
		t.Fatalf("dialer: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	_, err = dial(ctx, "tcp", "target.example:443")
	if err == nil {
		t.Fatal("代理黑洞必须在 ctx 到期时失败")
	}
	var connectErr *ProxyConnectRequestError
	if !errors.As(err, &connectErr) {
		t.Fatalf("err = %T %v, want ProxyConnectRequestError", err, err)
	}
	if errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("阶段错误不得被裸 ctx 超时替代: %v", err)
	}
}

// TestProxyTunnelRejectsOversizedConnectResponse 锁定 CONNECT 响应头有界：
// 代理持续发送响应头时必须在 64 KiB 处失败，不能无限增长读缓冲。
func TestProxyTunnelRejectsOversizedConnectResponse(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen oversize proxy: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		for {
			line, readErr := reader.ReadString('\n')
			if readErr != nil || line == "\r\n" || line == "\n" {
				break
			}
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nX-Fill: ")
		_, _ = io.CopyN(conn, strings.NewReader(strings.Repeat("a", maxProxyConnectResponseBytes+1024)), maxProxyConnectResponseBytes+1024)
	}()
	proxyURL, err := ParseProxyURL("http://" + listener.Addr().String())
	if err != nil {
		t.Fatalf("parse proxy: %v", err)
	}
	dial, err := NewProxyTunnelDialContext(proxyURL, ProxyTunnelDialerOptions{ConnectTimeout: 2 * time.Second})
	if err != nil {
		t.Fatalf("dialer: %v", err)
	}
	_, err = dial(context.Background(), "tcp", "target.example:443")
	var connectErr *ProxyConnectRequestError
	if !errors.As(err, &connectErr) {
		t.Fatalf("err = %T %v, want ProxyConnectRequestError", err, err)
	}
}

// TestProxyTunnelPreservesBufferedPostHeaderBytes 锁定 CONNECT 响应头同一次
// 读取中携带的隧道字节必须保留，不能被 bufio 缓冲吞掉或截断。
func TestProxyTunnelPreservesBufferedPostHeaderBytes(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen buffered proxy: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		for {
			line, readErr := reader.ReadString('\n')
			if readErr != nil || line == "\r\n" || line == "\n" {
				break
			}
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\npost-header-bytes")
		_, _ = io.Copy(io.Discard, reader)
	}()
	proxyURL, err := ParseProxyURL("http://" + listener.Addr().String())
	if err != nil {
		t.Fatalf("parse proxy: %v", err)
	}
	dial, err := NewProxyTunnelDialContext(proxyURL, ProxyTunnelDialerOptions{})
	if err != nil {
		t.Fatalf("dialer: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := dial(ctx, "tcp", "target.example:443")
	if err != nil {
		t.Fatalf("dial tunnel: %v", err)
	}
	defer conn.Close()
	buffer := make([]byte, len("post-header-bytes"))
	if _, err := io.ReadFull(conn, buffer); err != nil {
		t.Fatalf("read buffered bytes: %v", err)
	}
	if string(buffer) != "post-header-bytes" {
		t.Fatalf("buffered bytes = %q, want post-header-bytes", buffer)
	}
}

// TestProxyTunnelSkipsInterimResponses 锁定 CONNECT 建立阶段跳过 1xx 临时
// 响应（100 Continue / 103 Early Hints），最终 200 之后的隧道字节仍完整保留。
func TestProxyTunnelSkipsInterimResponses(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen interim proxy: %v", err)
	}
	t.Cleanup(func() { _ = listener.Close() })
	go func() {
		conn, acceptErr := listener.Accept()
		if acceptErr != nil {
			return
		}
		defer conn.Close()
		reader := bufio.NewReader(conn)
		for {
			line, readErr := reader.ReadString('\n')
			if readErr != nil || line == "\r\n" || line == "\n" {
				break
			}
		}
		_, _ = io.WriteString(conn, "HTTP/1.1 100 Continue\r\n\r\n"+
			"HTTP/1.1 103 Early Hints\r\nLink: </style.css>; rel=preload\r\n\r\n"+
			"HTTP/1.1 200 OK\r\n\r\npost-header-bytes")
		_, _ = io.Copy(io.Discard, reader)
	}()
	proxyURL, err := ParseProxyURL("http://" + listener.Addr().String())
	if err != nil {
		t.Fatalf("parse proxy: %v", err)
	}
	dial, err := NewProxyTunnelDialContext(proxyURL, ProxyTunnelDialerOptions{})
	if err != nil {
		t.Fatalf("dialer: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	conn, err := dial(ctx, "tcp", "target.example:443")
	if err != nil {
		t.Fatalf("dial tunnel: %v", err)
	}
	defer conn.Close()
	buffer := make([]byte, len("post-header-bytes"))
	if _, err := io.ReadFull(conn, buffer); err != nil {
		t.Fatalf("read buffered bytes: %v", err)
	}
	if string(buffer) != "post-header-bytes" {
		t.Fatalf("buffered bytes = %q, want post-header-bytes", buffer)
	}
}

// TestProxyTunnelCancellationUnblocksConnectRead 锁定客户端取消能中断阻塞中的
// CONNECT 响应读取，且不会把取消伪装成代理链路事实（返回 ctx 错误）。
func TestProxyTunnelCancellationUnblocksConnectRead(t *testing.T) {
	proxyAddr := startSilentConnectProxy(t)
	proxyURL, err := ParseProxyURL("http://" + proxyAddr)
	if err != nil {
		t.Fatalf("parse proxy: %v", err)
	}
	dial, err := NewProxyTunnelDialContext(proxyURL, ProxyTunnelDialerOptions{})
	if err != nil {
		t.Fatalf("dialer: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		time.Sleep(100 * time.Millisecond)
		cancel()
	}()
	_, err = dial(ctx, "tcp", "target.example:443")
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %T %v, want context.Canceled", err, err)
	}
}
