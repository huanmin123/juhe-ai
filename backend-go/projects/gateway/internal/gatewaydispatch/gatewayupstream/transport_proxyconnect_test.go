package gatewayupstream

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/url"
	"testing"
	"time"

	sharedupstreamhttp "github.com/huanminabc/juhe-ai/backend-go-platform/upstreamhttp"
)

// TestIsProxyConnectError 锁定代理主机连接失败判据（T317）：只有连接级
// dial/proxyconnect 失败算代理连接事实；代理 TLS 证书失败、本地 SOCKS5
// 目标解析失败与非连接阶段错误都不得归因代理主机。
func TestIsProxyConnectError(t *testing.T) {
	dialErr := &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connect: connection refused")}
	cases := []struct {
		name string
		err  error
		want bool
	}{
		{
			name: "socks_proxy_host_dial",
			err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
				Err: &net.OpError{Op: "dial", Net: "tcp", Addr: &net.TCPAddr{IP: net.ParseIP("127.0.0.1"), Port: 1}, Err: errors.New("connect: connection refused")}},
			want: true,
		},
		{
			name: "http_proxyconnect_wrapping_dial",
			err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
				Err: &net.OpError{Op: "proxyconnect", Net: "tcp", Err: dialErr}},
			want: true,
		},
		{
			name: "http_proxyconnect_wrapping_dns",
			err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
				Err: &net.OpError{Op: "proxyconnect", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "proxy.example"}}},
			want: true,
		},
		{
			name: "proxy_tls_verification_failure",
			err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
				Err: &net.OpError{Op: "proxyconnect", Net: "tcp",
					Err: errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority")}},
			want: false,
		},
		{
			name: "local_socks_target_resolution_failure",
			err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
				Err: &net.DNSError{Err: "no such host", Name: "up.example"}},
			want: false,
		},
		{
			name: "post_connection_read_op",
			err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
				Err: &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}},
			want: false,
		},
		{name: "plain_error", err: errors.New("连接被重置"), want: false},
		{name: "nil", err: nil, want: false},
	}
	for _, tc := range cases {
		if got := IsProxyConnectError(tc.err); got != tc.want {
			t.Fatalf("%s: IsProxyConnectError = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// TestClassifyProxyFailure 锁定 T320 两轴分类：连接级可恢复；TLS/SOCKS5
// 握手与 CONNECT 隧道拒绝是请求内终态；本地 SOCKS5 目标准备、普通上游
// TLS/读取失败和无代理场景不得归因代理链路。
func TestClassifyProxyFailure(t *testing.T) {
	proxyURL := "http://proxy.example:8080"
	cases := []struct {
		name          string
		err           error
		proxyURL      string
		targetScheme  string
		connectStatus int
		want          ProxyFailureKind
		wantScope     ProxyFailureScope
	}{
		{name: "nil", err: nil, proxyURL: proxyURL, targetScheme: "https", want: ProxyFailureNone, wantScope: ProxyFailureScopeProxy},
		{name: "direct_upstream_dial", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}},
			targetScheme: "https", want: ProxyFailureNone, wantScope: ProxyFailureScopeProxy},
		{name: "proxy_host_dial", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: &net.OpError{Op: "proxyconnect", Net: "tcp", Err: &net.OpError{Op: "dial", Net: "tcp", Err: errors.New("connection refused")}}},
			proxyURL: proxyURL, targetScheme: "https", want: ProxyFailureConnect, wantScope: ProxyFailureScopeProxy},
		{name: "proxy_host_dns", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: &net.OpError{Op: "proxyconnect", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: "proxy.example"}}},
			proxyURL: proxyURL, targetScheme: "https", want: ProxyFailureConnect, wantScope: ProxyFailureScopeProxy},
		{name: "proxy_tls_verification", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: &net.OpError{Op: "proxyconnect", Net: "tcp", Err: errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority")}},
			proxyURL: "https://proxy.example:8443", targetScheme: "https", want: ProxyFailureHandshake, wantScope: ProxyFailureScopeProxy},
		{name: "proxy_tls_read_break", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: &net.OpError{Op: "proxyconnect", Net: "tcp", Err: &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}}},
			proxyURL: "https://proxy.example:8443", targetScheme: "https", want: ProxyFailureHandshake, wantScope: ProxyFailureScopeProxy},
		{name: "connect_407", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: errors.New("Proxy Authentication Required")},
			proxyURL: proxyURL, targetScheme: "https", want: ProxyFailureTunnel, wantScope: ProxyFailureScopeProxy},
		{name: "connect_502", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: errors.New("Bad Gateway")},
			proxyURL: proxyURL, targetScheme: "https", want: ProxyFailureTunnel, wantScope: ProxyFailureScopeTarget},
		{name: "connect_504", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: errors.New("Gateway Timeout")},
			proxyURL: proxyURL, targetScheme: "https", want: ProxyFailureTunnel, wantScope: ProxyFailureScopeTarget},
		{name: "connect_503_stays_proxy_wide", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: errors.New("Service Unavailable")},
			proxyURL: proxyURL, targetScheme: "https", want: ProxyFailureTunnel, wantScope: ProxyFailureScopeProxy},
		{name: "connect_407_with_code", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: errors.New("407 Proxy Authentication Required")},
			proxyURL: proxyURL, targetScheme: "https", want: ProxyFailureTunnel, wantScope: ProxyFailureScopeProxy},
		{name: "connect_502_with_code", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: errors.New("502 Bad Gateway")},
			proxyURL: proxyURL, targetScheme: "https", want: ProxyFailureTunnel, wantScope: ProxyFailureScopeTarget},
		{name: "nonstandard_reason_from_hook", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: errors.New("Custom Teapot")},
			proxyURL: proxyURL, targetScheme: "https", connectStatus: 418, want: ProxyFailureTunnel, wantScope: ProxyFailureScopeProxy},
		{name: "empty_reason_from_hook", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: errors.New("unknown status code")},
			proxyURL: proxyURL, targetScheme: "https", connectStatus: 407, want: ProxyFailureTunnel, wantScope: ProxyFailureScopeProxy},
		{name: "connect_200_then_target_tls", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority")},
			proxyURL: proxyURL, targetScheme: "https", connectStatus: 200, want: ProxyFailureNone, wantScope: ProxyFailureScopeProxy},
		{name: "target_scope_from_hook", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: errors.New("unrecognized proxy error")},
			proxyURL: proxyURL, targetScheme: "https", connectStatus: 502, want: ProxyFailureTunnel, wantScope: ProxyFailureScopeTarget},
		{name: "status_without_proxy", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: errors.New("Proxy Authentication Required")},
			targetScheme: "https", want: ProxyFailureNone, wantScope: ProxyFailureScopeProxy},
		{name: "status_http_target", err: &url.Error{Op: "Post", URL: "http://up.example/v1/chat/completions",
			Err: errors.New("Proxy Authentication Required")},
			proxyURL: proxyURL, targetScheme: "http", want: ProxyFailureNone, wantScope: ProxyFailureScopeProxy},
		{name: "direct_upstream_tls", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority")},
			targetScheme: "https", want: ProxyFailureNone, wantScope: ProxyFailureScopeProxy},
		{name: "socks5_handshake", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: &sharedupstreamhttp.SOCKS5HandshakeError{Err: errors.New("SOCKS5 username/password authentication failed")}},
			proxyURL: "socks5://proxy.example:1080", targetScheme: "https", want: ProxyFailureHandshake, wantScope: ProxyFailureScopeProxy},
		{name: "socks5_connect_refused", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: &sharedupstreamhttp.SOCKS5ConnectError{Reply: 5}},
			proxyURL: "socks5://proxy.example:1080", targetScheme: "https", want: ProxyFailureTunnel, wantScope: ProxyFailureScopeTarget},
		{name: "socks5_connect_not_allowed", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: &sharedupstreamhttp.SOCKS5ConnectError{Reply: 2}},
			proxyURL: "socks5://proxy.example:1080", targetScheme: "https", want: ProxyFailureTunnel, wantScope: ProxyFailureScopeProxy},
		{name: "socks5_target_resolution", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: &sharedupstreamhttp.SOCKS5TargetError{Err: &net.DNSError{Err: "no such host", Name: "up.example"}}},
			proxyURL: "socks5://proxy.example:1080", targetScheme: "https", want: ProxyFailureNone, wantScope: ProxyFailureScopeProxy},
		{name: "post_connection_read", err: &url.Error{Op: "Post", URL: "https://up.example/v1/chat/completions",
			Err: &net.OpError{Op: "read", Net: "tcp", Err: errors.New("connection reset by peer")}},
			proxyURL: proxyURL, targetScheme: "https", want: ProxyFailureNone, wantScope: ProxyFailureScopeProxy},
	}
	for _, tc := range cases {
		got, scope := classifyProxyFailure(tc.err, tc.proxyURL, tc.targetScheme, tc.connectStatus)
		if got != tc.want || scope != tc.wantScope {
			t.Fatalf("%s: classifyProxyFailure = (%s, %s), want (%s, %s)", tc.name, got, scope, tc.want, tc.wantScope)
		}
	}
}

// TestRequestUpstreamMarksProxyTunnelRejection：真实 client.Do 经代理返回
// CONNECT 拒绝时，错误必须被标记为代理隧道拒绝；标准 reason、非标准
// reason、空 reason 与无 reason 都必须通过 OnProxyConnectResponse 的数值
// 状态码归因（不依赖错误文本）。502 是目标级范围，407 是代理级范围。
func TestRequestUpstreamMarksProxyTunnelRejection(t *testing.T) {
	cases := []struct {
		name      string
		status    string
		wantScope ProxyFailureScope
	}{
		{name: "407", status: "407 Proxy Authentication Required", wantScope: ProxyFailureScopeProxy},
		{name: "502", status: "502 Bad Gateway", wantScope: ProxyFailureScopeTarget},
		{name: "nonstandard_reason", status: "418 Custom Teapot", wantScope: ProxyFailureScopeProxy},
		{name: "empty_reason", status: "407 ", wantScope: ProxyFailureScopeProxy},
		{name: "no_reason", status: "407", wantScope: ProxyFailureScopeProxy},
	}
	for _, testCase := range cases {
		t.Run(testCase.name, func(t *testing.T) {
			proxy := startProxyStatusServer(t, testCase.status)
			defer proxy.Close()
			_, err := RequestUpstream(context.Background(), "https://up.example/v1/chat/completions", UpstreamRequestOptions{
				Method:          http.MethodPost,
				Body:            []byte(`{"model":"gpt-test"}`),
				ProxyURL:        "http://" + proxy.Addr().String(),
				DisableTimeouts: true,
			}, TransportDeps{})
			if err == nil {
				t.Fatal("代理拒绝 CONNECT 必须失败")
			}
			if got := ProxyFailureOf(err); got != ProxyFailureTunnel {
				t.Fatalf("ProxyFailureOf = %s, want tunnel: %v", got, err)
			}
			if got := ProxyFailureScopeOf(err); got != testCase.wantScope {
				t.Fatalf("ProxyFailureScopeOf = %s, want %s: %v", got, testCase.wantScope, err)
			}
			if !IsDialPhaseStartedTransportError(err) {
				t.Fatalf("代理隧道拒绝必须保持 dial 阶段分类: %v", err)
			}
			if IsProxyConnectStartedTransportError(err) {
				t.Fatal("隧道拒绝不是连接级失败")
			}
		})
	}
}

// startProxyStatusServer 返回一个只回固定 CONNECT 状态行的最小代理。
func startProxyStatusServer(t *testing.T, status string) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			go func(conn net.Conn) {
				defer conn.Close()
				_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
				buffer := make([]byte, 4096)
				_, _ = conn.Read(buffer)
				_, _ = conn.Write([]byte("HTTP/1.1 " + status + "\r\nContent-Length: 0\r\n\r\n"))
			}(conn)
		}
	}()
	return listener
}
