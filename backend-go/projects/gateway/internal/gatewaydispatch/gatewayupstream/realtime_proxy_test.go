package gatewayupstream

import (
	"errors"
	"fmt"
	"net"
	"testing"

	sharedupstreamhttp "github.com/huanminabc/juhe-ai/backend-go-platform/upstreamhttp"
)

// TestClassifyRealtimeProxyDialError 锁定 T327：实时链隧道拨号器的类型化
// 错误映射到与 /v1 相同的代理链路词表。CONNECT 数字状态码（含空/非标准
// reason phrase）由共享 dialer 保留，不再依赖文本；目标 TLS 与本地目标解析
// 失败不得误判为代理。
func TestClassifyRealtimeProxyDialError(t *testing.T) {
	proxyURL := "http://proxy.example:8080"
	cases := []struct {
		name      string
		err       error
		proxyURL  string
		want      ProxyFailureKind
		wantScope ProxyFailureScope
	}{
		{
			name: "proxy_host_dial", proxyURL: proxyURL,
			err:  &sharedupstreamhttp.ProxyHostDialError{Err: &net.OpError{Op: "dial", Net: "tcp", Addr: testAddr("proxy.example:8080"), Err: errors.New("connection refused")}},
			want: ProxyFailureConnect, wantScope: ProxyFailureScopeProxy,
		},
		{
			// net.Dialer 把 DNS 名解析后会把 IP 写入 OpError.Addr；配置代理时
			// 隧道 dialer 只拨代理主机，Addr 与代理 URL 文本不一致不代表这是
			// 目标拨号，拨号阶段本身就是代理链路证据。
			name: "proxy_host_dial_resolved_ip", proxyURL: proxyURL,
			err:  &sharedupstreamhttp.ProxyHostDialError{Err: &net.OpError{Op: "dial", Net: "tcp", Addr: testAddr("192.0.2.10:8080"), Err: errors.New("i/o timeout")}},
			want: ProxyFailureConnect, wantScope: ProxyFailureScopeProxy,
		},
		{
			name: "socks_proxy_host_dial", proxyURL: "socks5://proxy.example:1080",
			err:  &net.OpError{Op: "dial", Net: "tcp", Addr: testAddr("proxy.example:1080"), Err: errors.New("connection refused")},
			want: ProxyFailureConnect, wantScope: ProxyFailureScopeProxy,
		},
		{
			name: "proxy_tls_handshake", proxyURL: "https://proxy.example:8443",
			err:  &sharedupstreamhttp.ProxyTLSHandshakeError{Err: errors.New("x509: certificate signed by unknown authority")},
			want: ProxyFailureHandshake, wantScope: ProxyFailureScopeProxy,
		},
		{
			name: "proxy_connect_request_interrupted", proxyURL: proxyURL,
			err:  &sharedupstreamhttp.ProxyConnectRequestError{Err: errors.New("read: connection reset by peer")},
			want: ProxyFailureHandshake, wantScope: ProxyFailureScopeProxy,
		},
		{
			name: "connect_407", proxyURL: proxyURL,
			err:  &sharedupstreamhttp.ProxyConnectStatusError{StatusCode: 407},
			want: ProxyFailureTunnel, wantScope: ProxyFailureScopeProxy,
		},
		{
			name: "connect_503", proxyURL: proxyURL,
			err:  &sharedupstreamhttp.ProxyConnectStatusError{StatusCode: 503},
			want: ProxyFailureTunnel, wantScope: ProxyFailureScopeProxy,
		},
		{
			name: "connect_502", proxyURL: proxyURL,
			err:  &sharedupstreamhttp.ProxyConnectStatusError{StatusCode: 502},
			want: ProxyFailureTunnel, wantScope: ProxyFailureScopeTarget,
		},
		{
			name: "connect_504", proxyURL: proxyURL,
			err:  &sharedupstreamhttp.ProxyConnectStatusError{StatusCode: 504},
			want: ProxyFailureTunnel, wantScope: ProxyFailureScopeTarget,
		},
		{
			name: "socks_auth_rejected", proxyURL: "socks5://proxy.example:1080",
			err:  &sharedupstreamhttp.SOCKS5HandshakeError{Err: errors.New("SOCKS5 username/password authentication failed")},
			want: ProxyFailureHandshake, wantScope: ProxyFailureScopeProxy,
		},
		{
			name: "socks_connect_refused", proxyURL: "socks5://proxy.example:1080",
			err:  &sharedupstreamhttp.SOCKS5ConnectError{Reply: 5},
			want: ProxyFailureTunnel, wantScope: ProxyFailureScopeTarget,
		},
		{
			name: "socks_connect_forbidden", proxyURL: "socks5://proxy.example:1080",
			err:  &sharedupstreamhttp.SOCKS5ConnectError{Reply: 2},
			want: ProxyFailureTunnel, wantScope: ProxyFailureScopeProxy,
		},
		{
			name: "socks_local_target_resolution", proxyURL: "socks5://proxy.example:1080",
			err:  &sharedupstreamhttp.SOCKS5TargetError{Err: &net.DNSError{Err: "no such host", Name: "target.example"}},
			want: ProxyFailureNone, wantScope: ProxyFailureScopeProxy,
		},
		{
			name: "unsupported_scheme", proxyURL: "ftp://proxy.example:21",
			err:  sharedupstreamhttp.ErrProxySchemeUnsupported,
			want: ProxyFailureHandshake, wantScope: ProxyFailureScopeProxy,
		},
		{
			name: "malformed_proxy_url", proxyURL: "not-a-url",
			err:  fmt.Errorf("realtime proxy URL invalid: %w", sharedupstreamhttp.ErrProxyURLInvalid),
			want: ProxyFailureHandshake, wantScope: ProxyFailureScopeProxy,
		},
		{
			name: "target_tls_failure", proxyURL: proxyURL,
			err:  errors.New("tls: failed to verify certificate: x509: certificate signed by unknown authority"),
			want: ProxyFailureNone, wantScope: ProxyFailureScopeProxy,
		},
		{
			name: "no_proxy", proxyURL: "",
			err:  &sharedupstreamhttp.ProxyConnectStatusError{StatusCode: 407},
			want: ProxyFailureNone, wantScope: ProxyFailureScopeProxy,
		},
	}
	for _, tc := range cases {
		got, scope := ClassifyRealtimeProxyDialError(tc.err, tc.proxyURL)
		if got != tc.want || scope != tc.wantScope {
			t.Fatalf("%s: ClassifyRealtimeProxyDialError = (%s, %s), want (%s, %s)", tc.name, got, scope, tc.want, tc.wantScope)
		}
	}
}

type testNetAddr string

func (a testNetAddr) Network() string { return "tcp" }
func (a testNetAddr) String() string  { return string(a) }

func testAddr(value string) net.Addr { return testNetAddr(value) }
