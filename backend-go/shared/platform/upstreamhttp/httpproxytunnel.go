package upstreamhttp

import (
	"bufio"
	"context"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// ProxyHostDialError reports a TCP/DNS failure while connecting to the proxy
// host itself (connect phase: the proxy link may recover within the request
// wall clock).
type ProxyHostDialError struct{ Err error }

func (e *ProxyHostDialError) Error() string { return e.Err.Error() }
func (e *ProxyHostDialError) Unwrap() error { return e.Err }

// ProxyTLSHandshakeError reports a TLS handshake failure against an https
// proxy (configuration/terminal for the request).
type ProxyTLSHandshakeError struct{ Err error }

func (e *ProxyTLSHandshakeError) Error() string { return e.Err.Error() }
func (e *ProxyTLSHandshakeError) Unwrap() error { return e.Err }

// ProxyConnectRequestError reports a failure while writing the CONNECT request
// or reading its response (tunnel establishment interrupted; terminal).
type ProxyConnectRequestError struct{ Err error }

func (e *ProxyConnectRequestError) Error() string { return e.Err.Error() }
func (e *ProxyConnectRequestError) Unwrap() error { return e.Err }

// ProxyConnectStatusError reports a non-200 CONNECT response. Unlike the
// net/http transport hook path, this raw dialer always has the numeric status,
// including empty or non-standard reason phrases (which the stdlib collapses
// into an opaque error).
type ProxyConnectStatusError struct{ StatusCode int }

func (e *ProxyConnectStatusError) Error() string {
	return fmt.Sprintf("proxy CONNECT rejected: status=%d", e.StatusCode)
}

// ProxyTunnelDialerOptions configures the raw proxy tunnel dialer. TLSConfig
// applies only to https proxies; nil verifies the proxy host with the system
// roots. ConnectTimeout bounds proxy TCP connect + TLS + CONNECT response when
// ctx has no earlier deadline; zero keeps the caller context as the only bound.
type ProxyTunnelDialerOptions struct {
	TLSConfig      *tls.Config
	ConnectTimeout time.Duration
}

// maxProxyConnectResponseBytes bounds the proxy CONNECT response headers. A
// proxy that streams an unbounded header block must fail the dial instead of
// growing the read buffer indefinitely. Once the response is parsed
// successfully the same buffered reader continues the tunnel without a byte
// limit.
const maxProxyConnectResponseBytes = 64 << 10

// NewProxyTunnelDialContext returns a dial function that establishes a raw
// tunnel to addr through proxyURL and returns the established connection. It is
// the raw-connection counterpart of NewTransport for consumers that speak a
// non-HTTP protocol after the tunnel (for example a WebSocket client): the
// caller owns TLS to the target, so the tunnel only carries bytes.
//
// Supported schemes match NewTransport: http/https (CONNECT) and
// socks5/socks5h (SOCKS5 handshake; socks5h keeps remote DNS). Errors are
// returned as the typed errors above (or the SOCKS5* errors) so callers can
// reuse the shared proxy-link attribution instead of parsing text.
func NewProxyTunnelDialContext(proxyURL *url.URL, options ProxyTunnelDialerOptions) (func(context.Context, string, string) (net.Conn, error), error) {
	if proxyURL == nil || proxyURL.Host == "" {
		return nil, ErrProxyURLInvalid
	}
	switch strings.ToLower(proxyURL.Scheme) {
	case "http", "https":
		return newHTTPProxyTunnelDialContext(proxyURL, options), nil
	case "socks5", "socks5h":
		dial := NewSOCKS5DialContextWithGuard(proxyURL, strings.EqualFold(proxyURL.Scheme, "socks5h"), nil)
		if options.ConnectTimeout <= 0 {
			return dial, nil
		}
		return func(ctx context.Context, network, addr string) (net.Conn, error) {
			if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= options.ConnectTimeout {
				return dial(ctx, network, addr)
			}
			dialCtx, cancel := context.WithTimeout(ctx, options.ConnectTimeout)
			conn, err := dial(dialCtx, network, addr)
			// The SOCKS5 dialer stops its context.AfterFunc before returning a
			// successful conn, so canceling the timeout cannot close the tunnel.
			cancel()
			return conn, err
		}, nil
	default:
		return nil, ErrProxySchemeUnsupported
	}
}

func newHTTPProxyTunnelDialContext(proxyURL *url.URL, options ProxyTunnelDialerOptions) func(context.Context, string, string) (net.Conn, error) {
	scheme := strings.ToLower(proxyURL.Scheme)
	defaultPort := "80"
	if scheme == "https" {
		defaultPort = "443"
	}
	proxyPort := proxyURL.Port()
	if proxyPort == "" {
		proxyPort = defaultPort
	}
	proxyAddr := net.JoinHostPort(proxyURL.Hostname(), proxyPort)

	var tlsConfig *tls.Config
	if scheme == "https" {
		if options.TLSConfig != nil {
			tlsConfig = options.TLSConfig.Clone()
		} else {
			tlsConfig = &tls.Config{}
		}
		if tlsConfig.ServerName == "" {
			tlsConfig.ServerName = proxyURL.Hostname()
		}
	}

	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if network != "tcp" && network != "tcp4" && network != "tcp6" {
			return nil, fmt.Errorf("proxy tunnel unsupported network %q", network)
		}
		dialer := &net.Dialer{}
		var deadline time.Time
		if contextDeadline, ok := ctx.Deadline(); ok {
			deadline = contextDeadline
		}
		if options.ConnectTimeout > 0 {
			candidate := time.Now().Add(options.ConnectTimeout)
			if deadline.IsZero() || candidate.Before(deadline) {
				deadline = candidate
			}
			// Bound the TCP connect itself even when ctx has no deadline.
			dialer.Timeout = options.ConnectTimeout
		}
		rawConn, err := dialer.DialContext(ctx, "tcp", proxyAddr)
		if err != nil {
			if ctxErr := ctx.Err(); ctxErr != nil {
				if errors.Is(ctxErr, context.Canceled) {
					return nil, ctxErr
				}
				// Deadline while establishing the proxy link: keep the phase typed
				// so callers can attribute a proxy black-hole/handshake timeout
				// instead of losing it as a bare request timeout.
				return nil, &ProxyHostDialError{Err: err}
			}
			return nil, &ProxyHostDialError{Err: err}
		}
		stopCancellation := context.AfterFunc(ctx, func() { _ = rawConn.Close() })
		closeAndStop := func() {
			stopCancellation()
			_ = rawConn.Close()
		}
		if !deadline.IsZero() {
			if err := rawConn.SetDeadline(deadline); err != nil {
				closeAndStop()
				return nil, &ProxyConnectRequestError{Err: err}
			}
		}

		conn := net.Conn(rawConn)
		if tlsConfig != nil {
			tlsConn := tls.Client(rawConn, tlsConfig)
			if err := tlsConn.HandshakeContext(ctx); err != nil {
				closeAndStop()
				if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(ctxErr, context.Canceled) {
					return nil, ctxErr
				}
				return nil, &ProxyTLSHandshakeError{Err: err}
			}
			conn = tlsConn
		}
		if err := writeProxyConnectRequest(conn, proxyURL, addr); err != nil {
			closeAndStop()
			if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(ctxErr, context.Canceled) {
				return nil, ctxErr
			}
			return nil, &ProxyConnectRequestError{Err: err}
		}
		limitedReader := &proxyConnectResponseLimitReader{conn: conn, remaining: maxProxyConnectResponseBytes}
		reader := bufio.NewReader(limitedReader)
		connectRequest := &http.Request{
			Method: http.MethodConnect,
			URL:    &url.URL{Opaque: addr},
			Host:   addr,
		}
		var response *http.Response
		for {
			response, err = http.ReadResponse(reader, connectRequest)
			if err != nil {
				closeAndStop()
				if ctxErr := ctx.Err(); ctxErr != nil && errors.Is(ctxErr, context.Canceled) {
					return nil, ctxErr
				}
				return nil, &ProxyConnectRequestError{Err: err}
			}
			// Skip interim 1xx responses (100 Continue / 102 / 103); a 101 is a
			// protocol switch, not an interim CONNECT response, and stays final.
			if response.StatusCode >= 100 && response.StatusCode < 200 &&
				response.StatusCode != http.StatusSwitchingProtocols {
				continue
			}
			break
		}
		if response.StatusCode != http.StatusOK {
			closeAndStop()
			return nil, &ProxyConnectStatusError{StatusCode: response.StatusCode}
		}
		// Headers are parsed; the tunnel is unbounded from here on.
		limitedReader.remaining = -1
		if !stopCancellation() {
			_ = conn.Close()
			if ctxErr := ctx.Err(); ctxErr != nil {
				return nil, ctxErr
			}
			return nil, context.Canceled
		}
		_ = conn.SetDeadline(time.Time{})
		return &proxyTunnelConn{Conn: conn, reader: reader}, nil
	}
}

func writeProxyConnectRequest(conn net.Conn, proxyURL *url.URL, targetAddr string) error {
	var builder strings.Builder
	fmt.Fprintf(&builder, "CONNECT %s HTTP/1.1\r\nHost: %s\r\n", targetAddr, targetAddr)
	if proxyURL.User != nil {
		username := proxyURL.User.Username()
		password, _ := proxyURL.User.Password()
		credential := base64.StdEncoding.EncodeToString([]byte(username + ":" + password))
		fmt.Fprintf(&builder, "Proxy-Authorization: Basic %s\r\n", credential)
	}
	builder.WriteString("\r\n")
	_, err := io.WriteString(conn, builder.String())
	return err
}

var errProxyConnectResponseTooLarge = errors.New("proxy CONNECT response headers exceed limit")

// proxyConnectResponseLimitReader caps the bytes consumed while parsing the
// proxy CONNECT response. After the response is parsed the caller sets
// remaining=-1 so the same buffered reader can carry the unbounded tunnel.
type proxyConnectResponseLimitReader struct {
	conn      net.Conn
	remaining int64
}

func (r *proxyConnectResponseLimitReader) Read(p []byte) (int, error) {
	if r.remaining < 0 {
		return r.conn.Read(p)
	}
	if r.remaining == 0 {
		return 0, errProxyConnectResponseTooLarge
	}
	if int64(len(p)) > r.remaining {
		p = p[:r.remaining]
	}
	n, err := r.conn.Read(p)
	r.remaining -= int64(n)
	return n, err
}

// proxyTunnelConn preserves bytes buffered by the CONNECT response reader.
// The target must not speak before the client, but a proxy may still batch
// bytes after the response headers; dropping them would corrupt the tunnel.
type proxyTunnelConn struct {
	net.Conn
	reader *bufio.Reader
}

func (c *proxyTunnelConn) Read(p []byte) (int, error) { return c.reader.Read(p) }
