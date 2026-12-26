package upstreamhttp

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httptrace"
	"sync"
	"syscall"
	"testing"
	"time"
)

// CONNECT 的目标始终是测试服务器，绝不解析或拨号请求中的域名。
func localPhaseProxy(t *testing.T, target string) string {
	t.Helper()
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodConnect || r.Host != "example.com:443" {
			http.Error(w, "unexpected CONNECT", http.StatusBadRequest)
			return
		}
		upstream, err := net.Dial("tcp", target)
		if err != nil {
			http.Error(w, err.Error(), http.StatusBadGateway)
			return
		}
		defer upstream.Close()
		conn, rw, err := w.(http.Hijacker).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()
		if _, err := io.WriteString(conn, "HTTP/1.1 200 OK\r\n\r\n"); err != nil {
			t.Error(err)
			return
		}
		go func() {
			_, _ = io.Copy(upstream, rw.Reader)
			_ = upstream.Close()
		}()
		_, _ = io.Copy(conn, upstream)
	}))
	t.Cleanup(proxy.Close)
	return proxy.URL
}

// 重放 PrepareSafeUpstreamRequestURL 先查目标、再用 ClientPool 发请求的顺序。
// 仅校验各阶段实际是否发生。日志耗时是本机样本，不用作延迟门槛。
func TestStrictPreflightAndReusedProxyTLSPhases(t *testing.T) {
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNoContent)
	}))
	t.Cleanup(server.Close)
	proxy := localPhaseProxy(t, server.Listener.Addr().String())
	resolver := &fakeResolver{addresses: []net.IPAddr{{IP: net.ParseIP("1.2.3.4")}}}
	guard := NewDialGuard(URLSecurityConfig{PrivateOriginAllowlist: map[string]bool{proxy: true}}, resolver, &net.Dialer{
		Control: func(_, address string, _ syscall.RawConn) error {
			if "http://"+address != proxy {
				return fmt.Errorf("禁止拨号到回环代理以外的地址 %s", address)
			}
			return nil
		},
	})
	pool := NewClientPool()
	t.Cleanup(pool.CloseIdleConnections)
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	for i := 0; i < 2; i++ {
		start := time.Now()
		if err := guard.ValidateHost(ctx, "example.com", "443"); err != nil {
			t.Fatal(err)
		}
		preflight := time.Since(start)
		if len(resolver.hosts) != i+1 || resolver.hosts[i] != "example.com" {
			t.Fatalf("第 %d 次请求应独立解析目标，实际=%v", i+1, resolver.hosts)
		}
		client, err := pool.Client(proxy, TransportOptions{DialGuard: guard})
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			roots := x509.NewCertPool()
			roots.AddCert(server.Certificate())
			client.Transport.(*http.Transport).TLSClientConfig = &tls.Config{RootCAs: roots}
		}
		observation := &ProxyConnectObservation{}
		var mu sync.Mutex
		events := make(map[string]time.Time)
		mark := func(name string) {
			mu.Lock()
			defer mu.Unlock()
			events[name] = time.Now()
		}
		trace := &httptrace.ClientTrace{
			GetConn:           func(string) { mark("get") },
			ConnectStart:      func(string, string) { mark("dial") },
			ConnectDone:       func(string, string, error) { mark("tcp") },
			TLSHandshakeStart: func() { mark("tls") },
			TLSHandshakeDone:  func(tls.ConnectionState, error) { mark("secure") },
			GotConn: func(info httptrace.GotConnInfo) {
				if info.Reused {
					mark("reused")
				}
				mark("got")
			},
			WroteRequest: func(httptrace.WroteRequestInfo) { mark("sent") },
		}
		reqCtx := httptrace.WithClientTrace(WithProxyConnectObservation(ctx, observation), trace)
		req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, "https://example.com/", nil)
		if err != nil {
			t.Fatal(err)
		}
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		headers := time.Now()
		_ = res.Body.Close()
		if res.StatusCode != http.StatusNoContent || res.TLS == nil || len(res.TLS.VerifiedChains) == 0 {
			t.Fatalf("响应头或 TLS 校验结果异常，状态=%d", res.StatusCode)
		}
		mu.Lock()
		dial, tcp, handshake, secure := events["dial"], events["tcp"], events["tls"], events["secure"]
		get, got, sent, reused := events["get"], events["got"], events["sent"], !events["reused"].IsZero()
		mu.Unlock()
		if get.IsZero() || got.IsZero() || sent.IsZero() || reused != (i == 1) {
			t.Fatalf("第 %d 次请求缺少阶段记录或复用错误，复用=%v", i+1, reused)
		}
		if i == 0 {
			if dial.IsZero() || tcp.IsZero() || handshake.IsZero() || secure.IsZero() || observation.StatusCode() != http.StatusOK {
				t.Fatal("首次连接应完成 TCP、CONNECT 和 TLS 握手")
			}
		} else if !dial.IsZero() || !tcp.IsZero() || !handshake.IsZero() || !secure.IsZero() || observation.StatusCode() != 0 {
			t.Fatal("复用连接不应再次拨号、建立隧道或握手")
		}
		t.Logf("请求=%d 预检=%v 解析次数=1 复用=%v 取连接总计=%v TCP=%v CONNECT阶段=%v TLS=%v 写请求至响应头=%v",
			i+1, preflight, reused, got.Sub(get), tcp.Sub(dial), handshake.Sub(tcp), secure.Sub(handshake), headers.Sub(sent))
	}
	// 已有可复用连接时，目标变为全受限地址仍应拒绝。
	resolver.addresses = []net.IPAddr{{IP: net.ParseIP("127.0.0.1")}}
	var unsafe *UnsafeResolvedUpstreamURLError
	if err := guard.ValidateHost(ctx, "example.com", "443"); !errors.As(err, &unsafe) || len(resolver.hosts) != 3 {
		t.Fatalf("第三次严格预检未拒绝已变更的解析结果，错误=%v 解析记录=%v", err, resolver.hosts)
	}
}
