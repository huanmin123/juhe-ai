package gatewayupstream

import (
	"errors"
	"net"
	"strings"

	sharedupstreamhttp "github.com/huanminabc/juhe-ai/backend-go-platform/upstreamhttp"
)

// ClassifyRealtimeProxyDialError maps the errors returned by the realtime
// proxy tunnel dialer onto the shared proxy-link taxonomy. The realtime chain
// cannot use RequestUpstream (it speaks WebSocket), so it establishes the
// tunnel through upstreamhttp.NewProxyTunnelDialContext and lets gorilla do the
// target TLS/WS handshake. That dialer returns typed errors for every proxy
// phase, including the numeric CONNECT status (also for empty/non-standard
// reason phrases), so attribution no longer depends on text matching:
//   - ProxyHostDialError / bare net.OpError{dial} (SOCKS5 proxy host) → connect;
//   - ProxyTLSHandshakeError / ProxyConnectRequestError / SOCKS5HandshakeError
//     → handshake (terminal for the request);
//   - ProxyConnectStatusError / SOCKS5ConnectError → tunnel, with 502/504 and
//     SOCKS5 replies 3/4/5/6 scoped to the target host.
//
// Local target preparation failures (SOCKS5TargetError) and target TLS/WS
// failures after the tunnel are not proxy-link facts and stay unattributed.
func ClassifyRealtimeProxyDialError(err error, proxyURL string) (ProxyFailureKind, ProxyFailureScope) {
	if err == nil || strings.TrimSpace(proxyURL) == "" {
		return ProxyFailureNone, ProxyFailureScopeProxy
	}
	var hostDialErr *sharedupstreamhttp.ProxyHostDialError
	if errors.As(err, &hostDialErr) {
		return ProxyFailureConnect, ProxyFailureScopeProxy
	}
	var proxyTLSHandshakeErr *sharedupstreamhttp.ProxyTLSHandshakeError
	if errors.As(err, &proxyTLSHandshakeErr) {
		return ProxyFailureHandshake, ProxyFailureScopeProxy
	}
	var proxyConnectRequestErr *sharedupstreamhttp.ProxyConnectRequestError
	if errors.As(err, &proxyConnectRequestErr) {
		return ProxyFailureHandshake, ProxyFailureScopeProxy
	}
	var proxyConnectStatusErr *sharedupstreamhttp.ProxyConnectStatusError
	if errors.As(err, &proxyConnectStatusErr) {
		return ProxyFailureTunnel, proxyFailureScopeFromHTTPStatus(proxyConnectStatusErr.StatusCode)
	}
	var socksTargetErr *sharedupstreamhttp.SOCKS5TargetError
	if errors.As(err, &socksTargetErr) {
		// Local target parsing/resolution failed before the proxy CONNECT; this
		// is a local preparation fact, not a proxy-link failure.
		return ProxyFailureNone, ProxyFailureScopeProxy
	}
	var socksConnectErr *sharedupstreamhttp.SOCKS5ConnectError
	if errors.As(err, &socksConnectErr) {
		return ProxyFailureTunnel, proxyFailureScopeFromSOCKS5Reply(socksConnectErr.Reply)
	}
	var socksHandshakeErr *sharedupstreamhttp.SOCKS5HandshakeError
	if errors.As(err, &socksHandshakeErr) {
		return ProxyFailureHandshake, ProxyFailureScopeProxy
	}
	// The SOCKS5 dialer surfaces a proxy-host TCP/DNS failure as a bare dial
	// OpError (net.Dialer may put the resolved IP in Addr, so the phase itself
	// is the proof, not the address).
	var opErr *net.OpError
	if errors.As(err, &opErr) && opErr.Op == "dial" {
		return ProxyFailureConnect, ProxyFailureScopeProxy
	}
	if errors.Is(err, sharedupstreamhttp.ErrProxyURLInvalid) || errors.Is(err, sharedupstreamhttp.ErrProxySchemeUnsupported) {
		// Configuration/unsupported-scheme failure: the proxy link can never be
		// established for this request, so treat it as a terminal handshake
		// failure and skip the same proxy instead of retrying every account.
		return ProxyFailureHandshake, ProxyFailureScopeProxy
	}
	// chainRealtimeProxyDialContext wraps the shared sentinel with a stable
	// prefix; keep a text fallback for callers that surface only the message.
	if strings.Contains(strings.ToLower(err.Error()), "realtime proxy url invalid") {
		return ProxyFailureHandshake, ProxyFailureScopeProxy
	}
	return ProxyFailureNone, ProxyFailureScopeProxy
}
