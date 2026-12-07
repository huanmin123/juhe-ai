package upstreamhttp

import (
	"context"
	"errors"
	"io"
	"net"
	"net/url"
	"testing"
	"time"
)

// TestSOCKS5DialerReturnsTypedProxyFailures 锁定 SOCKS5 拨号器对认证/握手
// 失败与 CONNECT 隧道拒绝的类型化输出（T320）：网关据此做代理链路归因，
// 不再依赖错误文本匹配。
func TestSOCKS5DialerReturnsTypedProxyFailures(t *testing.T) {
	t.Run("handshake", func(t *testing.T) {
		listener := startScriptedSOCKS5Proxy(t, func(conn net.Conn) {
			buffer := make([]byte, 64)
			_, _ = conn.Read(buffer)
			_, _ = conn.Write([]byte{0x05, 0xff})
		})
		defer listener.Close()
		_, err := dialSOCKS5Proxy(t, listener)
		var handshakeErr *SOCKS5HandshakeError
		if !errors.As(err, &handshakeErr) {
			t.Fatalf("error type = %T, want SOCKS5HandshakeError: %v", err, err)
		}
	})

	t.Run("handshake deadline keeps phase attribution", func(t *testing.T) {
		listener, listenErr := net.Listen("tcp", "127.0.0.1:0")
		if listenErr != nil {
			t.Fatalf("listen: %v", listenErr)
		}
		defer listener.Close()
		go func() {
			conn, acceptErr := listener.Accept()
			if acceptErr != nil {
				return
			}
			defer conn.Close()
			buffer := make([]byte, 64)
			_, _ = conn.Read(buffer)
			<-t.Context().Done()
		}()
		proxyURL, parseErr := url.Parse("socks5://" + listener.Addr().String())
		if parseErr != nil {
			t.Fatalf("parse proxy url: %v", parseErr)
		}
		dial := NewSOCKS5DialContext(proxyURL, true)
		ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
		defer cancel()
		_, err := dial(ctx, "tcp", "up.example:443")
		var handshakeErr *SOCKS5HandshakeError
		if !errors.As(err, &handshakeErr) {
			t.Fatalf("error type = %T, want SOCKS5HandshakeError: %v", err, err)
		}
		if errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("握手阶段错误不得被裸 ctx 超时替代: %v", err)
		}
	})

	t.Run("tunnel", func(t *testing.T) {
		listener := startScriptedSOCKS5Proxy(t, func(conn net.Conn) {
			buffer := make([]byte, 64)
			_, _ = conn.Read(buffer)
			_, _ = conn.Write([]byte{0x05, 0x00})
			_, _ = conn.Read(buffer)
			_, _ = conn.Write([]byte{0x05, 0x05, 0x00, 0x01, 0, 0, 0, 0, 0, 0})
		})
		defer listener.Close()
		_, err := dialSOCKS5Proxy(t, listener)
		var connectErr *SOCKS5ConnectError
		if !errors.As(err, &connectErr) {
			t.Fatalf("error type = %T, want SOCKS5ConnectError: %v", err, err)
		}
		if connectErr.Reply != 0x05 {
			t.Fatalf("reply = %d, want 5", connectErr.Reply)
		}
	})
}

func dialSOCKS5Proxy(t *testing.T, listener net.Listener) (net.Conn, error) {
	t.Helper()
	proxyURL, err := url.Parse("socks5://" + listener.Addr().String())
	if err != nil {
		t.Fatalf("parse proxy url: %v", err)
	}
	dial := NewSOCKS5DialContext(proxyURL, true)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return dial(ctx, "tcp", "up.example:443")
}

func startScriptedSOCKS5Proxy(t *testing.T, script func(net.Conn)) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("listen: %v", err)
	}
	go func() {
		conn, err := listener.Accept()
		if err != nil {
			return
		}
		defer conn.Close()
		_ = conn.SetDeadline(time.Now().Add(2 * time.Second))
		script(conn)
		_, _ = io.Copy(io.Discard, conn)
	}()
	return listener
}
